package hud

import (
	"context"
	"errors"
	"fmt"
	"image/color"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

const (
	maxWorkspaceFileEntries  = 2000
	maxWorkspaceTreeEntries  = 20000
	maxWorkspacePreviewBytes = 64 << 10
	workspaceFilesLoading    = "Loading workspace files…"
	workspaceFilesEmptyHint  = "Select a file from the tree on the right to start."

	fileTabGap           float32 = 6
	fileTabMinWidth      float32 = 68
	fileTabMaxWidth      float32 = 220
	fileTabHeight        float32 = 30
	fileTabHideIconWidth float32 = 96
	fileTreePaneWidth    float32 = 280
)

type workspaceFileEntry struct {
	name      string
	relative  string
	directory bool
	linkedDir bool
}

// Bulk expansion skips Git metadata and linked directories, which can point to ancestors.
func (entry workspaceFileEntry) canExpand(showHidden bool) bool {
	return entry.directory && !entry.linkedDir && entry.name != ".git" &&
		(showHidden || !strings.HasPrefix(entry.name, "."))
}

type workspaceFileRow struct {
	workspaceFileEntry
	depth int
}

type workspaceFileBranch struct {
	entries []workspaceFileEntry
	cancel  context.CancelFunc
}

type workspaceFileTab struct {
	entry        workspaceFileEntry
	text         string
	loading      bool
	failed       bool
	revision     uint64
	scrollOffset fyne.Position
	cancel       context.CancelFunc
}

type workspaceFilesPane struct {
	dispatch func(func())
	ctx      context.Context
	cancel   context.CancelFunc

	rootPath        string
	workspace       string
	generation      uint64
	previewRevision uint64
	entries         []workspaceFileEntry
	visible         []workspaceFileRow
	branches        map[string]*workspaceFileBranch
	expandAllCancel context.CancelFunc
	tabs            []*workspaceFileTab
	selected        string
	showHidden      bool

	// These operations are replaceable in tests to gate stale workspace results.
	readDirectory func(context.Context, string, string) ([]workspaceFileEntry, bool, error)
	readPreview   func(context.Context, string, string) (string, error)

	location           *widget.Label
	status             *widget.Label
	filter             *widget.Entry
	list               *widget.List
	preview            *widget.Label
	previewScroll      *container.Scroll
	collapse           *widget.Button
	expand             *widget.Button
	tabBar             *fyne.Container
	tabScroll          *container.Scroll
	viewerHost         *fyne.Container
	fileView           fyne.CanvasObject
	fileHeaderIdentity *fyne.Container
	fileHeader         *fyne.Container
	fileStatus         *widget.Label
	emptyView          fyne.CanvasObject
	emptyTitle         *canvas.Text
	emptyMessage       *widget.Label
	treePane           *fyne.Container
	treeToggle         *tapSurface
	treeCount          *canvas.Text
	rootLayout         *fyne.Container
	rootView           fyne.CanvasObject
}

func currentWorkspaceTheme() fyne.Theme {
	if app := fyne.CurrentApp(); app != nil {
		if current := app.Settings().Theme(); current != nil {
			return current
		}
	}
	return WorkspaceTheme()
}

func newWorkspaceFilesPane(dispatches ...func(func())) *workspaceFilesPane {
	dispatch := fyne.Do
	if len(dispatches) > 0 && dispatches[0] != nil {
		dispatch = dispatches[0]
	}
	style := currentWorkspaceTheme()
	controls := toolbarTheme{Theme: style}
	cardLists := cardListTheme{Theme: style}

	p := &workspaceFilesPane{
		dispatch:      dispatch,
		showHidden:    true,
		readDirectory: readWorkspaceDirectoryPath,
		readPreview:   readWorkspacePreviewPath,
		location:      widget.NewLabel("No checkout attached"),
		status:        widget.NewLabel("Attach a checkout to this workspace to browse files."),
		filter:        widget.NewEntry(),
		preview:       selectableLabel(""),
		fileStatus:    widget.NewLabel(""),
		emptyTitle:    chatText("No checkout attached", 15, chatBright, fyne.TextStyle{Bold: true}),
		emptyMessage:  widget.NewLabel("Attach a checkout to this workspace to browse files."),
		treeCount:     chatText("0", 10, chatCyanText, fyne.TextStyle{Monospace: true}),
	}
	p.location.Truncation = fyne.TextTruncateClip
	p.status.Importance = widget.LowImportance
	p.status.Truncation = fyne.TextTruncateEllipsis
	p.fileStatus.Importance = widget.LowImportance
	p.filter.SetPlaceHolder("Filter files…")
	p.collapse = widget.NewButton("Collapse All", p.collapseAll)
	p.expand = widget.NewButton("Expand All", p.expandAll)
	p.updateTreeButtons()

	hidden := widget.NewCheck("Hidden", func(show bool) {
		p.cancelExpandAll()
		p.showHidden = show
		p.refreshVisible()
	})
	p.filter.OnChanged = func(string) { p.refreshVisible() }

	p.list = widget.NewList(
		func() int { return len(p.visible) },
		func() fyne.CanvasObject {
			bg := chatSurface(color.Transparent, color.Transparent, 5)
			label := widget.NewLabel("file")
			label.Truncation = fyne.TextTruncateEllipsis
			dot := canvas.NewCircle(color.Transparent)
			dotBox := container.NewCenter(container.NewGridWrap(fyne.NewSquareSize(6), dot))
			return container.New(layout.NewCustomPaddedLayout(1, 1, 6, 6),
				container.NewStack(bg, container.New(layout.NewCustomPaddedLayout(0, 0, 4, 8),
					container.NewBorder(nil, nil, nil, dotBox, label))))
		},
		func(id widget.ListItemID, obj fyne.CanvasObject) {
			if id < 0 || id >= len(p.visible) {
				return
			}
			row := p.visible[id]
			prefix := strings.Repeat("    ", row.depth)
			if row.directory {
				if p.branches[row.relative] != nil {
					prefix += "▾  "
				} else {
					prefix += "▸  "
				}
			} else {
				prefix += "    "
			}
			outer := obj.(*fyne.Container)
			stack := outer.Objects[0].(*fyne.Container)
			bg := stack.Objects[0].(*canvas.Rectangle)
			padded := stack.Objects[1].(*fyne.Container)
			border := padded.Objects[0].(*fyne.Container)
			label := border.Objects[0].(*widget.Label)
			dotCenter := border.Objects[1].(*fyne.Container)
			dotWrap := dotCenter.Objects[0].(*fyne.Container)
			dot := dotWrap.Objects[0].(*canvas.Circle)
			label.SetText(prefix + row.name)
			switch {
			case !row.directory && row.relative == p.selected:
				bg.FillColor = tint(chatCyan, 38)
				bg.StrokeColor = tint(chatCyan, 128)
				dot.FillColor = chatCyan
			case !row.directory && p.findTab(row.relative) != nil:
				bg.FillColor = chatCard
				bg.StrokeColor = chatBorderStrong
				dot.FillColor = chatMuted
			default:
				bg.FillColor = color.Transparent
				bg.StrokeColor = color.Transparent
				dot.FillColor = color.Transparent
			}
			bg.Refresh()
			dot.Refresh()
		},
	)
	p.list.HideSeparators = true
	p.list.OnSelected = func(id widget.ListItemID) {
		if id < 0 || id >= len(p.visible) {
			return
		}
		entry := p.visible[id].workspaceFileEntry
		p.list.Unselect(id)
		if entry.directory {
			p.toggleDirectory(entry.relative)
			return
		}
		p.openPreview(entry)
	}
	hidden.SetChecked(true)

	// Right-hand tree panel mirrors Chat's Network Agents roster panel.
	treeHeading := container.New(layout.NewCustomPaddedLayout(8, 6, 12, 12),
		container.New(layout.NewCustomPaddedVBoxLayout(3),
			chatText("PROJECT FILES", 11, chatBright, fyne.TextStyle{Bold: true}),
			chatText("Click a file to open it in a tab", 11, chatDim, fyne.TextStyle{})))
	treeActions := container.NewThemeOverride(
		container.NewBorder(nil, nil, container.NewHBox(p.collapse, p.expand), hidden),
		controls,
	)
	treeControls := container.New(layout.NewCustomPaddedVBoxLayout(0),
		treeHeading,
		widget.NewSeparator(),
		container.New(layout.NewCustomPaddedLayout(8, 6, 10, 10), p.filter),
		container.New(layout.NewCustomPaddedLayout(0, 6, 10, 10), treeActions),
		container.New(layout.NewCustomPaddedLayout(0, 6, 10, 10), p.status),
		widget.NewSeparator(),
	)
	treeEdge := canvas.NewRectangle(chatBorder)
	treeEdge.SetMinSize(fyne.NewSize(1, 0))
	treeBody := container.NewBorder(treeControls, nil, nil, nil, container.NewThemeOverride(p.list, cardLists))
	p.treePane = container.NewStack(
		container.NewGridWrap(fyne.NewSize(fileTreePaneWidth, 0)),
		canvas.NewRectangle(chatBackground),
		container.NewBorder(nil, nil, treeEdge, nil, treeBody),
	)

	// Right-panel toggle button in the top toolbar, matching Chat's Network Agents toggle.
	p.treeToggle = newTapSurface(
		chatSurface(chatCard, tint(chatCyan, 102), 5),
		container.New(layout.NewCustomPaddedLayout(4, 4, 10, 8),
			container.New(layout.NewCustomPaddedHBoxLayout(6),
				container.NewCenter(chatIcon(theme.NewColoredResource(theme.FolderOpenIcon(), theme.ColorNamePrimary), 14)),
				container.NewCenter(chatText("Project Files", 12, chatBody, fyne.TextStyle{})),
				container.NewCenter(container.NewStack(
					chatSurface(tint(chatCyan, 38), color.Transparent, 4),
					container.New(layout.NewCustomPaddedLayout(1, 1, 6, 6), p.treeCount),
				)),
			)),
		func() { p.setTreeVisible(!p.treePane.Visible()) },
	)

	// Top toolbar mirrors Chat's toolbar.
	locationRow := container.NewBorder(nil, nil,
		container.NewCenter(chatIcon(theme.FolderOpenIcon(), 14)), nil,
		p.location,
	)
	toolbarItems := container.NewBorder(nil, nil, nil, container.NewCenter(p.treeToggle), locationRow)
	toolbar := container.NewStack(canvas.NewRectangle(chatPanel), container.New(layout.NewCustomPaddedLayout(4, 4, 10, 10), toolbarItems))

	// Auto-contracting open-file tabs strip.
	p.tabBar = container.New(&contractingTabLayout{gap: fileTabGap, minWidth: fileTabMinWidth, maxWidth: fileTabMaxWidth})
	p.tabScroll = container.NewHScroll(p.tabBar)
	tabs := container.NewStack(canvas.NewRectangle(chatBackground), container.New(layout.NewCustomPaddedLayout(6, 6, 10, 10), p.tabScroll))
	top := container.New(layout.NewCustomPaddedVBoxLayout(0), toolbar, widget.NewSeparator(), tabs, widget.NewSeparator())

	// Empty state when no file is open.
	p.emptyTitle.Alignment = fyne.TextAlignCenter
	p.emptyMessage.Alignment = fyne.TextAlignCenter
	p.emptyMessage.Wrapping = fyne.TextWrapWord
	p.emptyMessage.Importance = widget.LowImportance
	emptyCardWidth := canvas.NewRectangle(color.Transparent)
	emptyCardWidth.SetMinSize(fyne.NewSize(380, 0))
	emptyCard := container.NewStack(
		emptyCardWidth,
		chatSurface(chatPanel, chatBorder, 10),
		container.New(layout.NewCustomPaddedLayout(20, 20, 28, 28),
			container.New(layout.NewCustomPaddedVBoxLayout(6),
				container.NewCenter(chatIcon(theme.DocumentIcon(), 28)),
				p.emptyTitle,
				p.emptyMessage,
			)),
	)
	p.emptyView = container.NewStack(canvas.NewRectangle(chatBackground), container.NewCenter(emptyCard))

	// Active file viewer panel, mirroring Chat's header + scrollable content surface.
	p.preview.Wrapping = fyne.TextWrapWord
	p.preview.TextStyle = fyne.TextStyle{Monospace: true}
	p.previewScroll = container.NewVScroll(container.New(layout.NewCustomPaddedLayout(12, 12, 16, 16), p.preview))
	p.fileHeaderIdentity = container.NewStack()
	p.fileHeader = container.NewStack(canvas.NewRectangle(chatPanel),
		container.New(layout.NewCustomPaddedLayout(4, 4, 12, 10),
			container.NewBorder(nil, nil, nil, p.fileStatus, p.fileHeaderIdentity)))
	p.fileView = container.NewBorder(
		container.New(layout.NewCustomPaddedVBoxLayout(0), p.fileHeader, widget.NewSeparator()),
		nil, nil, nil,
		container.NewStack(canvas.NewRectangle(chatBackground), p.previewScroll),
	)

	p.viewerHost = container.NewStack(p.emptyView)
	center := container.NewBorder(top, nil, nil, nil, p.viewerHost)
	p.rootLayout = container.NewBorder(nil, nil, nil, p.treePane, center)
	p.rootView = container.NewStack(canvas.NewRectangle(chatBackground), p.rootLayout)
	p.refreshTabs()
	return p
}

func (p *workspaceFilesPane) Content() fyne.CanvasObject { return p.rootView }

func (p *workspaceFilesPane) setTreeVisible(visible bool) {
	p.treeToggle.background.StrokeColor = chatBorderStrong
	if visible {
		p.treeToggle.background.StrokeColor = tint(chatCyan, 102)
		p.treePane.Show()
	} else {
		p.treePane.Hide()
	}
	p.treeToggle.background.Refresh()
	if p.rootLayout != nil {
		p.rootLayout.Refresh()
	}
	p.scrollActiveTabIntoView()
}

func (b *Browser) syncWorkspaceFiles() {
	if b.workspaceFiles == nil {
		return
	}
	pane := b.workspaceFiles
	path := b.selection.CheckoutPath
	if local := b.localRailProjects[b.localRailSelection]; local != "" {
		path = local
	}
	if pane.workspace != b.activeWorkspaceID || pane.rootPath != path {
		pane.Bind(b.activeWorkspaceID, path)
	}
}

// Bind replaces the checkout and cancels its pending tree and preview reads.
func (p *workspaceFilesPane) Bind(workspaceID, checkout string) {
	p.cancelTabLoads()
	p.cancelExpandAll()
	if p.cancel != nil {
		p.cancel()
	}
	p.ctx, p.cancel = context.WithCancel(context.Background())
	p.generation++
	p.previewRevision++
	p.workspace = workspaceID
	p.rootPath = ""
	p.entries = nil
	p.visible = nil
	p.branches = make(map[string]*workspaceFileBranch)
	p.tabs = nil
	p.selected = ""
	p.preview.SetText("")
	p.fileStatus.SetText("")
	p.filter.SetText("")
	p.list.Refresh()
	if strings.TrimSpace(workspaceID) == "" || strings.TrimSpace(checkout) == "" {
		p.location.SetText("No checkout attached")
		p.status.SetText("Attach a checkout to this workspace to browse files.")
		p.setEmptyPrompt("No checkout attached", "Attach a checkout to this workspace to browse files.")
		p.refreshTabs()
		p.syncViewer()
		p.updateTreeCount()
		p.updateTreeButtons()
		return
	}
	rootPath, err := canonicalWorkspaceRoot(checkout)
	if err != nil {
		p.location.SetText(checkout)
		p.status.SetText("Checkout unavailable: " + err.Error())
		p.setEmptyPrompt("Checkout unavailable", "Checkout unavailable: "+err.Error())
		p.refreshTabs()
		p.syncViewer()
		p.updateTreeCount()
		p.updateTreeButtons()
		return
	}
	p.rootPath = rootPath
	p.location.SetText(rootPath)
	p.setEmptyPrompt("No file open", workspaceFilesEmptyHint)
	p.refreshTabs()
	p.syncViewer()
	p.loadDirectory(".")
}

func (p *workspaceFilesPane) Close() {
	p.cancelTabLoads()
	p.cancelExpandAll()
	if p.cancel != nil {
		p.cancel()
		p.cancel = nil
	}
	p.ctx = nil
	p.generation++
	p.previewRevision++
	p.workspace = ""
	p.rootPath = ""
	p.entries = nil
	p.visible = nil
	p.branches = make(map[string]*workspaceFileBranch)
	p.tabs = nil
	p.selected = ""
	p.preview.SetText("")
	p.fileStatus.SetText("")
	p.setEmptyPrompt("No checkout attached", "Attach a checkout to this workspace to browse files.")
	p.refreshTabs()
	p.syncViewer()
	p.list.Refresh()
	p.updateTreeCount()
	p.updateTreeButtons()
}

func (p *workspaceFilesPane) setEmptyPrompt(title, message string) {
	p.emptyTitle.Text = title
	p.emptyTitle.Refresh()
	p.emptyMessage.SetText(message)
}

func canonicalWorkspaceRoot(checkout string) (string, error) {
	absolute, err := filepath.Abs(checkout)
	if err != nil {
		return "", err
	}
	canonical, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(canonical)
	if err != nil || !info.IsDir() {
		return "", errors.New("attached checkout is not a directory")
	}
	return canonical, nil
}

func listWorkspaceDirectory(root *os.Root, relative string) ([]workspaceFileEntry, bool, error) {
	return listWorkspaceDirectoryContext(context.Background(), root, relative)
}

func listWorkspaceDirectoryContext(ctx context.Context, root *os.Root, relative string) ([]workspaceFileEntry, bool, error) {
	if root == nil || !validWorkspaceRelative(relative) {
		return nil, false, errors.New("directory is outside this workspace")
	}
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	info, err := root.Stat(relative)
	if err != nil {
		return nil, false, err
	}
	if !info.IsDir() {
		return nil, false, errors.New("workspace entry is not a directory")
	}
	directoryRoot, err := root.OpenRoot(relative)
	if err != nil {
		return nil, false, err
	}
	directory, err := directoryRoot.Open(".")
	if err != nil {
		_ = directoryRoot.Close()
		return nil, false, err
	}
	names, err := directory.Readdirnames(maxWorkspaceFileEntries + 1)
	closeErr := directory.Close()
	rootCloseErr := directoryRoot.Close()
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, false, err
	}
	if closeErr != nil {
		return nil, false, closeErr
	}
	if rootCloseErr != nil {
		return nil, false, rootCloseErr
	}
	truncated := len(names) > maxWorkspaceFileEntries
	if truncated {
		names = names[:maxWorkspaceFileEntries]
	}
	entries := make([]workspaceFileEntry, 0, len(names))
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		child := name
		if relative != "." {
			child = path.Join(relative, name)
		}
		// Stat follows only links that remain inside os.Root and never opens a
		// FIFO/device. Special files and links outside the checkout are omitted.
		info, err := root.Stat(child)
		if err != nil || (!info.IsDir() && !info.Mode().IsRegular()) {
			continue
		}
		entry := workspaceFileEntry{name: name, relative: child, directory: info.IsDir()}
		if entry.directory {
			link, err := root.Lstat(child)
			entry.linkedDir = err != nil || !link.IsDir()
		}
		entries = append(entries, entry)
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].directory != entries[j].directory {
			return entries[i].directory
		}
		a, b := strings.ToLower(entries[i].name), strings.ToLower(entries[j].name)
		if a == b {
			return entries[i].name < entries[j].name
		}
		return a < b
	})
	return entries, truncated, nil
}

func readWorkspaceDirectoryPath(ctx context.Context, rootPath, relative string) ([]workspaceFileEntry, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return nil, false, err
	}
	defer root.Close()
	entries, truncated, err := listWorkspaceDirectoryContext(ctx, root, relative)
	if ctx.Err() != nil {
		return nil, false, ctx.Err()
	}
	return entries, truncated, err
}

func readWorkspacePreview(root *os.Root, relative string) (string, error) {
	return readWorkspacePreviewContext(context.Background(), root, relative)
}

func readWorkspacePreviewContext(ctx context.Context, root *os.Root, relative string) (string, error) {
	if root == nil || relative == "." || !validWorkspaceRelative(relative) {
		return "", errors.New("choose a file inside this workspace")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	// Check the rooted file type before opening, so a named pipe or device
	// cannot block a preview request. Open uses os.Root for the confinement check.
	info, err := root.Stat(relative)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("preview is available for regular files only")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	file, err := openWorkspacePreviewFile(root, relative)
	if err != nil {
		return "", err
	}
	defer file.Close()
	info, err = file.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("preview is available for regular files only")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxWorkspacePreviewBytes+1))
	if err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	truncated := len(data) > maxWorkspacePreviewBytes
	if truncated {
		data = data[:maxWorkspacePreviewBytes]
	}
	if strings.IndexByte(string(data), 0) >= 0 {
		return "Binary file — preview unavailable", nil
	}
	preview := strings.ToValidUTF8(string(data), "\ufffd")
	if truncated {
		preview += "\n[Preview limited to 64 KiB]"
	}
	return preview, nil
}

func readWorkspacePreviewPath(ctx context.Context, rootPath, relative string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return "", err
	}
	defer root.Close()
	preview, err := readWorkspacePreviewContext(ctx, root, relative)
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	return preview, err
}

func validWorkspaceRelative(relative string) bool {
	if !fs.ValidPath(relative) {
		return false
	}
	native := filepath.FromSlash(relative)
	return !filepath.IsAbs(native) && filepath.VolumeName(native) == ""
}

func (p *workspaceFilesPane) toggleDirectory(relative string) {
	p.cancelExpandAll()
	if p.branches[relative] != nil {
		loading := false
		for name, child := range p.branches {
			if name == relative || strings.HasPrefix(name, relative+"/") {
				if child.cancel != nil {
					child.cancel()
				}
				delete(p.branches, name)
				continue
			}
			loading = loading || child.cancel != nil
		}
		if !loading && p.status.Text == workspaceFilesLoading {
			p.status.SetText("")
		}
		p.refreshVisible()
		return
	}
	p.loadDirectory(relative)
}

func (p *workspaceFilesPane) loadDirectory(relative string) {
	if p.ctx == nil || p.rootPath == "" || !validWorkspaceRelative(relative) {
		return
	}
	ctx, cancel := context.WithCancel(p.ctx)
	branch := &workspaceFileBranch{cancel: cancel}
	p.branches[relative] = branch
	p.status.SetText(workspaceFilesLoading)
	p.refreshVisible()
	rootPath, reader := p.rootPath, p.readDirectory
	go func() {
		entries, truncated, err := reader(ctx, rootPath, relative)
		p.dispatch(func() {
			if ctx.Err() != nil || p.branches[relative] != branch {
				return
			}
			cancel()
			branch.cancel = nil
			if err != nil {
				delete(p.branches, relative)
				p.status.SetText("Cannot browse " + relative + ": " + err.Error())
			} else {
				branch.entries = entries
				if relative == "." {
					p.entries = entries
				}
				status := fmt.Sprintf("%d items", len(entries))
				if truncated {
					status += " · showing first 2000"
				}
				p.status.SetText(status)
			}
			p.refreshVisible()
		})
	}()
}

func (p *workspaceFilesPane) collapseAll() {
	p.cancelExpandAll()
	for name, branch := range p.branches {
		if name != "." {
			if branch.cancel != nil {
				branch.cancel()
			}
			delete(p.branches, name)
		}
	}
	p.status.SetText("")
	p.refreshVisible()
}

func (p *workspaceFilesPane) expandAll() {
	if p.ctx == nil || p.expandAllCancel != nil || p.expand.Disabled() {
		return
	}
	ctx, cancel := context.WithCancel(p.ctx)
	p.expandAllCancel = cancel
	p.status.SetText("Expanding workspace folders…")
	p.updateTreeButtons()
	rootPath, reader, entries, showHidden := p.rootPath, p.readDirectory, p.entries, p.showHidden
	go func() {
		branches := make(map[string]*workspaceFileBranch)
		remaining := maxWorkspaceTreeEntries - len(entries)
		limited, unreadable := false, false
		var expand func([]workspaceFileEntry)
		expand = func(entries []workspaceFileEntry) {
			for _, entry := range entries {
				if ctx.Err() != nil {
					return
				}

				if !entry.canExpand(showHidden) {
					continue
				}
				if remaining <= 0 {
					limited = true
					return
				}
				children, truncated, err := reader(ctx, rootPath, entry.relative)
				if err != nil {
					unreadable = true
					continue
				}
				if len(children) > remaining {
					children = children[:remaining]
					limited = true
				}
				remaining -= len(children)
				limited = limited || truncated
				branches[entry.relative] = &workspaceFileBranch{entries: children}
				expand(children)
			}
		}
		expand(entries)
		p.dispatch(func() {
			if ctx.Err() != nil {
				return
			}
			p.cancelExpandAll()

			for name, branch := range branches {
				if current := p.branches[name]; current != nil && current.cancel != nil {
					current.cancel()
				}
				p.branches[name] = branch
			}
			if limited {
				p.status.SetText("Some folders exceeded the expansion limit.")
			} else if unreadable {
				p.status.SetText("Some folders could not be opened.")
			}
			p.refreshVisible()
		})
	}()
}

func (p *workspaceFilesPane) cancelExpandAll() {
	if p.expandAllCancel != nil {
		p.expandAllCancel()
		p.expandAllCancel = nil
		p.status.SetText("")
	}
}

func (p *workspaceFilesPane) findTab(relative string) *workspaceFileTab {
	for _, tab := range p.tabs {
		if tab.entry.relative == relative {
			return tab
		}
	}
	return nil
}

func (p *workspaceFilesPane) saveActiveScrollOffset() {
	if p.selected == "" || p.previewScroll == nil {
		return
	}
	if current := p.findTab(p.selected); current != nil {
		current.scrollOffset = p.previewScroll.Offset
	}
}

func (p *workspaceFilesPane) openPreview(entry workspaceFileEntry) {
	if p.ctx == nil || !validWorkspaceRelative(entry.relative) || entry.directory {
		return
	}
	if entry.name == "" {
		entry.name = path.Base(entry.relative)
	}
	if existing := p.findTab(entry.relative); existing != nil {
		p.selectTab(existing.entry.relative)
		if existing.failed {
			p.loadTabPreview(existing)
		}
		return
	}
	p.saveActiveScrollOffset()
	tab := &workspaceFileTab{entry: entry}
	p.tabs = append(p.tabs, tab)
	p.selected = entry.relative
	p.loadTabPreview(tab)
	p.refreshTabs()
	p.syncViewer()
	p.list.Refresh()
}

func (p *workspaceFilesPane) loadTabPreview(tab *workspaceFileTab) {
	if p.ctx == nil || tab == nil {
		return
	}
	if tab.cancel != nil {
		tab.cancel()
		tab.cancel = nil
	}
	workspaceCtx := p.ctx
	ctx, cancel := context.WithCancel(workspaceCtx)
	tab.cancel = cancel
	p.previewRevision++
	tab.revision = p.previewRevision
	tab.loading = true
	tab.failed = false
	tab.text = "Loading preview…"
	workspace, rootPath := p.workspace, p.rootPath
	generation, revision, relative := p.generation, tab.revision, tab.entry.relative
	reader := p.readPreview
	if p.selected == relative {
		p.preview.SetText(tab.text)
		p.fileStatus.SetText("Loading…")
	}
	go func() {
		preview, err := reader(ctx, rootPath, relative)
		p.dispatch(func() {
			if ctx.Err() != nil || p.ctx != workspaceCtx || p.workspace != workspace || p.rootPath != rootPath || p.generation != generation {
				return
			}
			current := p.findTab(relative)
			if current != tab || current.revision != revision {
				return
			}
			tab.cancel = nil
			cancel()
			tab.loading = false
			if err != nil {
				tab.failed = true
				tab.text = "Preview unavailable: " + err.Error()
			} else {
				tab.failed = false
				tab.text = preview
			}
			if p.selected == relative {
				p.preview.SetText(tab.text)
				if tab.failed {
					p.fileStatus.SetText("Unavailable")
				} else {
					p.fileStatus.SetText("")
				}
			}
		})
	}()
}

func (p *workspaceFilesPane) selectTab(relative string) {
	if p.selected == relative {
		p.scrollActiveTabIntoView()
		return
	}
	if p.findTab(relative) == nil {
		return
	}
	p.saveActiveScrollOffset()
	p.selected = relative
	p.refreshTabs()
	p.syncViewer()
	p.list.Refresh()
}

func (p *workspaceFilesPane) closeTab(relative string) {
	index := slices.IndexFunc(p.tabs, func(tab *workspaceFileTab) bool { return tab.entry.relative == relative })
	if index < 0 {
		return
	}
	tab := p.tabs[index]
	if tab.cancel != nil {
		tab.cancel()
		tab.cancel = nil
	}
	wasActive := p.selected == relative
	p.tabs = slices.Delete(p.tabs, index, index+1)
	if wasActive {
		if len(p.tabs) == 0 {
			p.selected = ""
			p.preview.SetText("")
			p.fileStatus.SetText("")
		} else {
			next := index - 1
			if next < 0 {
				next = 0
			}
			p.selected = p.tabs[next].entry.relative
		}
	}
	p.refreshTabs()
	if wasActive {
		p.syncViewer()
	}
	p.list.Refresh()
}

func (p *workspaceFilesPane) cancelTabLoads() {
	for _, tab := range p.tabs {
		if tab.cancel != nil {
			tab.cancel()
			tab.cancel = nil
		}
	}
}

func (p *workspaceFilesPane) syncViewer() {
	tab := p.findTab(p.selected)
	if tab == nil {
		p.preview.SetText("")
		p.fileStatus.SetText("")
		p.viewerHost.Objects = []fyne.CanvasObject{p.emptyView}
		p.viewerHost.Refresh()
		return
	}
	p.fileHeaderIdentity.Objects = []fyne.CanvasObject{fileIdentityRow(tab.entry)}
	p.fileHeader.Refresh()
	p.preview.SetText(tab.text)
	switch {
	case tab.loading:
		p.fileStatus.SetText("Loading…")
	case tab.failed:
		p.fileStatus.SetText("Unavailable")
	default:
		p.fileStatus.SetText("")
	}
	if p.previewScroll != nil {
		p.previewScroll.Offset = tab.scrollOffset
		p.previewScroll.Refresh()
	}
	p.viewerHost.Objects = []fyne.CanvasObject{p.fileView}
	p.viewerHost.Refresh()
}

func (p *workspaceFilesPane) refreshTabs() {
	p.tabBar.RemoveAll()
	if len(p.tabs) == 0 {
		p.tabBar.Add(container.NewCenter(chatText("No files open", 11, chatDim, fyne.TextStyle{Italic: true})))
		p.tabScroll.Offset = fyne.Position{}
		p.tabBar.Refresh()
		p.tabScroll.Refresh()
		return
	}
	labels := fileTabLabels(p.tabs)
	for i, tab := range p.tabs {
		relative := tab.entry.relative
		widget := newFileTabWidget(
			labels[i],
			relative == p.selected,
			func() { p.selectTab(relative) },
			func() { p.closeTab(relative) },
		)
		p.tabBar.Add(widget)
	}
	p.tabBar.Refresh()
	p.tabScroll.Refresh()
	p.scrollActiveTabIntoView()
}

func (p *workspaceFilesPane) scrollActiveTabIntoView() {
	if p.tabScroll == nil || p.selected == "" {
		return
	}
	viewport := p.tabScroll.Size().Width
	if viewport <= 0 {
		return
	}
	index := slices.IndexFunc(p.tabs, func(tab *workspaceFileTab) bool { return tab.entry.relative == p.selected })
	if index < 0 || index >= len(p.tabBar.Objects) {
		return
	}
	active := p.tabBar.Objects[index]
	contentWidth := p.tabBar.Size().Width
	if contentWidth <= viewport {
		if p.tabScroll.Offset.X != 0 {
			p.tabScroll.Offset.X = 0
			p.tabScroll.Refresh()
		}
		return
	}
	left := active.Position().X
	right := left + active.Size().Width
	offsetX := p.tabScroll.Offset.X
	switch {
	case left < offsetX:
		offsetX = left
	case right > offsetX+viewport:
		offsetX = right - viewport
	}
	maxOffset := max(float32(0), contentWidth-viewport)
	offsetX = min(max(offsetX, 0), maxOffset)
	if offsetX != p.tabScroll.Offset.X {
		p.tabScroll.Offset.X = offsetX
		p.tabScroll.Refresh()
	}
}

func (p *workspaceFilesPane) refreshVisible() {
	query := strings.ToLower(strings.TrimSpace(p.filter.Text))
	p.visible = p.visible[:0]
	var appendRows func([]workspaceFileEntry, int)
	appendRows = func(entries []workspaceFileEntry, depth int) {
		for _, entry := range entries {
			if !p.showHidden && strings.HasPrefix(entry.name, ".") {
				continue
			}
			if !entry.directory && !strings.Contains(strings.ToLower(entry.name), query) {
				continue
			}
			p.visible = append(p.visible, workspaceFileRow{workspaceFileEntry: entry, depth: depth})
			if branch := p.branches[entry.relative]; branch != nil {
				appendRows(branch.entries, depth+1)
			}
		}
	}
	appendRows(p.entries, 0)
	p.list.Refresh()
	p.updateTreeCount()
	p.updateTreeButtons()
}

func (p *workspaceFilesPane) updateTreeCount() {
	p.treeCount.Text = strconv.Itoa(len(p.visible))
	p.treeCount.Refresh()
}

func (p *workspaceFilesPane) updateTreeButtons() {
	p.collapse.Disable()
	p.expand.Disable()
	if len(p.branches) > 1 || p.expandAllCancel != nil {
		p.collapse.Enable()
	}
	if p.expandAllCancel == nil {
		for _, entry := range p.entries {
			if entry.canExpand(p.showHidden) {
				p.expand.Enable()
				break
			}
		}
	}
}

func fileIdentityRow(entry workspaceFileEntry) fyne.CanvasObject {
	name := entry.name
	if name == "" {
		name = path.Base(entry.relative)
	}
	text := name
	if entry.relative != "" && entry.relative != name {
		text += "  ·  " + entry.relative
	}
	label := widget.NewLabel(text)
	label.TextStyle = fyne.TextStyle{Bold: true}
	label.Truncation = fyne.TextTruncateEllipsis
	return container.NewBorder(nil, nil,
		container.NewCenter(chatIcon(theme.DocumentIcon(), 15)), nil,
		label,
	)
}

// fileTabLabels names each open tab by its basename, adding parent path
// segments only when two open files share the same basename.
func fileTabLabels(tabs []*workspaceFileTab) []string {
	labels := make([]string, len(tabs))
	counts := make(map[string]int, len(tabs))
	for i, tab := range tabs {
		name := tab.entry.name
		if name == "" {
			name = path.Base(tab.entry.relative)
		}
		labels[i] = name
		counts[name]++
	}
	for i, tab := range tabs {
		if counts[labels[i]] <= 1 {
			continue
		}
		dir := path.Dir(tab.entry.relative)
		if dir != "." && dir != "" {
			labels[i] = path.Join(path.Base(dir), labels[i])
		}
	}
	// If two tabs still collide after adding one parent segment, fall back to
	// their full relative paths.
	dedup := make(map[string]int, len(tabs))
	for _, label := range labels {
		dedup[label]++
	}
	for i, tab := range tabs {
		if dedup[labels[i]] > 1 {
			labels[i] = tab.entry.relative
		}
	}
	return labels
}

// contractingTabWidths allocates tab widths across available pixels. Tabs keep
// their preferred width (clamped to [minW, maxW]) while everything fits, then
// contract smoothly from widest to narrowest via water-filling down to minW.
func contractingTabWidths(preferred []float32, available, gap, minW, maxW float32) []float32 {
	n := len(preferred)
	if n == 0 {
		return nil
	}
	clamped := make([]float32, n)
	var total float32
	for i, w := range preferred {
		clamped[i] = min(max(w, minW), maxW)
		total += clamped[i]
	}
	budget := available - gap*float32(n-1)
	if budget <= 0 || float32(n)*minW >= budget {
		widths := make([]float32, n)
		for i := range widths {
			widths[i] = minW
		}
		return widths
	}
	if total <= budget {
		return clamped
	}
	order := make([]int, n)
	for i := range order {
		order[i] = i
	}
	sort.Slice(order, func(i, j int) bool {
		return clamped[order[i]] < clamped[order[j]]
	})
	widths := make([]float32, n)
	remaining := budget
	for pos, idx := range order {
		fair := remaining / float32(n-pos)
		if clamped[idx] <= fair {
			widths[idx] = clamped[idx]
			remaining -= clamped[idx]
		} else {
			for _, rest := range order[pos:] {
				widths[rest] = max(minW, fair)
			}
			break
		}
	}
	return widths
}

func measureTabText(text string, size float32, style fyne.TextStyle) fyne.Size {
	if text == "" {
		return fyne.NewSize(0, size)
	}
	if app := fyne.CurrentApp(); app != nil && app.Driver() != nil {
		return fyne.MeasureText(text, size, style)
	}
	return fyne.NewSize(float32(len([]rune(text)))*size*0.6, size*1.2)
}

// fitTabLabel returns text unchanged if it fits within avail pixels, or the
// longest rune prefix with a trailing ellipsis that fits.
func fitTabLabel(text string, avail, size float32, style fyne.TextStyle) string {
	if avail <= 0 || text == "" {
		return ""
	}
	if measureTabText(text, size, style).Width <= avail {
		return text
	}
	ellipsis := "…"
	if measureTabText(ellipsis, size, style).Width > avail {
		return ""
	}
	runes := []rune(text)
	lo, hi := 0, len(runes)
	for lo < hi {
		mid := (lo + hi + 1) / 2
		candidate := string(runes[:mid]) + ellipsis
		if measureTabText(candidate, size, style).Width <= avail {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	if lo == 0 {
		return ellipsis
	}
	return string(runes[:lo]) + ellipsis
}

type contractingTabLayout struct {
	gap      float32
	minWidth float32
	maxWidth float32
}

func (l *contractingTabLayout) MinSize(objects []fyne.CanvasObject) fyne.Size {
	if len(objects) == 0 {
		return fyne.NewSize(0, fileTabHeight)
	}
	if _, ok := objects[0].(*fileTabWidget); !ok {
		minSize := objects[0].MinSize()
		return fyne.NewSize(minSize.Width, max(fileTabHeight, minSize.Height))
	}
	width := float32(len(objects))*l.minWidth + float32(max(0, len(objects)-1))*l.gap
	return fyne.NewSize(width, fileTabHeight)
}

func (l *contractingTabLayout) Layout(objects []fyne.CanvasObject, size fyne.Size) {
	if len(objects) == 0 {
		return
	}
	if _, ok := objects[0].(*fileTabWidget); !ok {
		child := objects[0]
		minSize := child.MinSize()
		w := min(minSize.Width, size.Width)
		if w <= 0 {
			w = minSize.Width
		}
		h := min(minSize.Height, size.Height)
		child.Move(fyne.NewPos(0, max(0, (size.Height-h)/2)))
		child.Resize(fyne.NewSize(w, h))
		return
	}
	preferred := make([]float32, len(objects))
	for i, obj := range objects {
		preferred[i] = obj.(*fileTabWidget).preferredWidth()
	}
	widths := contractingTabWidths(preferred, size.Width, l.gap, l.minWidth, l.maxWidth)
	var x float32
	y := max(0, (size.Height-fileTabHeight)/2)
	for i, obj := range objects {
		obj.Move(fyne.NewPos(x, y))
		obj.Resize(fyne.NewSize(widths[i], fileTabHeight))
		x += widths[i] + l.gap
	}
}

type fileTabWidget struct {
	widget.BaseWidget
	fullText string
	active   bool
	hovered  bool
	onSelect func()
	onClose  func()
	closeBtn *tapSurface
}

func newFileTabWidget(label string, active bool, onSelect, onClose func()) *fileTabWidget {
	t := &fileTabWidget{
		fullText: label,
		active:   active,
		onSelect: onSelect,
		onClose:  onClose,
	}
	t.closeBtn = newTapSurface(
		canvas.NewRectangle(color.Transparent),
		container.NewCenter(chatIcon(theme.CancelIcon(), 12)),
		func() {
			if t.onClose != nil {
				t.onClose()
			}
		},
	)
	t.ExtendBaseWidget(t)
	return t
}

func (t *fileTabWidget) preferredWidth() float32 {
	const (
		leftPad   float32 = 9
		iconSize  float32 = 13
		iconGap   float32 = 6
		textGap   float32 = 6
		closeSize float32 = 20
		rightPad  float32 = 4
	)
	textW := measureTabText(t.fullText, 12, fyne.TextStyle{}).Width
	return min(max(leftPad+iconSize+iconGap+textW+textGap+closeSize+rightPad, fileTabMinWidth), fileTabMaxWidth)
}

func (t *fileTabWidget) MinSize() fyne.Size {
	return fyne.NewSize(fileTabMinWidth, fileTabHeight)
}

func (t *fileTabWidget) Tapped(*fyne.PointEvent) {
	if t.onSelect != nil {
		t.onSelect()
	}
}

func (t *fileTabWidget) MouseIn(*desktop.MouseEvent) {
	t.hovered = true
	t.Refresh()
}

func (t *fileTabWidget) MouseMoved(*desktop.MouseEvent) {}

func (t *fileTabWidget) MouseOut() {
	t.hovered = false
	t.Refresh()
}

func (t *fileTabWidget) Cursor() desktop.Cursor { return desktop.PointerCursor }

func (t *fileTabWidget) CreateRenderer() fyne.WidgetRenderer {
	bg := chatSurface(chatPanel, chatBorder, 6)
	icon := chatIcon(theme.DocumentIcon(), 13)
	label := chatText(t.fullText, 12, chatMuted, fyne.TextStyle{})
	r := &fileTabRenderer{
		tab:   t,
		bg:    bg,
		icon:  icon,
		label: label,
	}
	r.applyStyle()
	return r
}

type fileTabRenderer struct {
	tab   *fileTabWidget
	bg    *canvas.Rectangle
	icon  *canvas.Image
	label *canvas.Text
}

func (r *fileTabRenderer) applyStyle() {
	switch {
	case r.tab.active:
		r.bg.FillColor = chatCard
		r.bg.StrokeColor = tint(chatCyan, 128)
		r.label.Color = chatBright
	case r.tab.hovered:
		r.bg.FillColor = chatRaised
		r.bg.StrokeColor = chatBorderStrong
		r.label.Color = chatBody
	default:
		r.bg.FillColor = chatPanel
		r.bg.StrokeColor = chatBorder
		r.label.Color = chatMuted
	}
}

func (r *fileTabRenderer) Layout(size fyne.Size) {
	const (
		leftPad   float32 = 9
		iconSize  float32 = 13
		iconGap   float32 = 6
		textGap   float32 = 4
		closeSize float32 = 20
		rightPad  float32 = 4
	)
	r.bg.Move(fyne.NewPos(0, 0))
	r.bg.Resize(size)

	closeX := max(float32(0), size.Width-rightPad-closeSize)
	r.tab.closeBtn.Move(fyne.NewPos(closeX, max(0, (size.Height-closeSize)/2)))
	r.tab.closeBtn.Resize(fyne.NewSize(closeSize, closeSize))

	textX := leftPad
	if size.Width >= fileTabHideIconWidth {
		r.icon.Show()
		r.icon.Move(fyne.NewPos(leftPad, max(0, (size.Height-iconSize)/2)))
		r.icon.Resize(fyne.NewSquareSize(iconSize))
		textX = leftPad + iconSize + iconGap
	} else {
		r.icon.Hide()
	}

	avail := closeX - textGap - textX
	fitted := fitTabLabel(r.tab.fullText, avail, 12, fyne.TextStyle{})
	r.label.Text = fitted
	textSize := measureTabText(fitted, 12, fyne.TextStyle{})
	r.label.Move(fyne.NewPos(textX, max(0, (size.Height-textSize.Height)/2)))
	r.label.Resize(fyne.NewSize(max(0, avail), textSize.Height))
	r.label.Refresh()
}

func (r *fileTabRenderer) MinSize() fyne.Size {
	return fyne.NewSize(fileTabMinWidth, fileTabHeight)
}

func (r *fileTabRenderer) Refresh() {
	r.applyStyle()
	if sz := r.tab.Size(); sz.Width > 0 && sz.Height > 0 {
		r.Layout(sz)
	}
	r.bg.Refresh()
	r.icon.Refresh()
	r.label.Refresh()
	r.tab.closeBtn.Refresh()
}

func (r *fileTabRenderer) Objects() []fyne.CanvasObject {
	return []fyne.CanvasObject{r.bg, r.icon, r.label, r.tab.closeBtn}
}

func (r *fileTabRenderer) Destroy() {}
