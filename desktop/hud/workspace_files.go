package hud

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"
)

const (
	maxWorkspaceFileEntries  = 2000
	maxWorkspaceTreeEntries  = 20000
	maxWorkspacePreviewBytes = 64 << 10
	workspaceFilesLoading    = "Loading workspace files…"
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

type workspaceFilesPane struct {
	dispatch func(func())
	ctx      context.Context
	cancel   context.CancelFunc
	opCancel context.CancelFunc

	rootPath        string
	workspace       string
	generation      uint64
	previewRevision uint64
	entries         []workspaceFileEntry
	visible         []workspaceFileRow
	branches        map[string]*workspaceFileBranch
	expandAllCancel context.CancelFunc
	selected        string
	showHidden      bool

	// These operations are replaceable in tests to gate stale workspace results.
	readDirectory func(context.Context, string, string) ([]workspaceFileEntry, bool, error)
	readPreview   func(context.Context, string, string) (string, error)

	location *widget.Label
	status   *widget.Label
	filter   *widget.Entry
	list     *widget.List
	preview  *widget.Label
	collapse *widget.Button
	expand   *widget.Button
	rootView fyne.CanvasObject
}

func newWorkspaceFilesPane(dispatches ...func(func())) *workspaceFilesPane {
	dispatch := fyne.Do
	if len(dispatches) > 0 && dispatches[0] != nil {
		dispatch = dispatches[0]
	}
	p := &workspaceFilesPane{
		dispatch: dispatch, showHidden: true,
		readDirectory: readWorkspaceDirectoryPath,
		readPreview:   readWorkspacePreviewPath,
		location:      widget.NewLabel("No checkout attached"),
		status:        widget.NewLabel("Attach a checkout to this workspace to browse files."),
		filter:        widget.NewEntry(), preview: widget.NewLabel(""),
	}
	p.location.Truncation = fyne.TextTruncateClip
	p.filter.SetPlaceHolder("Filter files")
	p.collapse = widget.NewButton("Collapse All", p.collapseAll)
	p.expand = widget.NewButton("Expand All", p.expandAll)
	p.updateTreeButtons()
	hidden := widget.NewCheck("Hidden", func(show bool) {
		p.cancelExpandAll()
		p.showHidden = show
		p.refreshVisible()
	})

	p.filter.OnChanged = func(string) { p.refreshVisible() }
	p.list = widget.NewList(func() int { return len(p.visible) }, func() fyne.CanvasObject { return widget.NewLabel("file") }, func(id widget.ListItemID, obj fyne.CanvasObject) {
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
		obj.(*widget.Label).SetText(prefix + row.name)
	})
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
	toolbar := container.NewBorder(nil, nil, container.NewHBox(p.collapse, p.expand), hidden, p.location)
	left := container.NewBorder(container.NewVBox(toolbar, p.filter, p.status), nil, nil, nil, p.list)
	p.preview.Wrapping = fyne.TextWrapWord
	split := container.NewVSplit(left, container.NewVScroll(p.preview))
	split.Offset = .58
	p.rootView = split
	return p
}

func (p *workspaceFilesPane) Content() fyne.CanvasObject { return p.rootView }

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
	p.cancelOperation()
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
	p.selected = ""
	p.preview.SetText("")
	p.filter.SetText("")
	p.list.Refresh()
	if strings.TrimSpace(workspaceID) == "" || strings.TrimSpace(checkout) == "" {
		p.location.SetText("No checkout attached")
		p.status.SetText("Attach a checkout to this workspace to browse files.")
		p.updateTreeButtons()
		return
	}
	rootPath, err := canonicalWorkspaceRoot(checkout)
	if err != nil {
		p.location.SetText(checkout)
		p.status.SetText("Checkout unavailable: " + err.Error())
		p.updateTreeButtons()
		return
	}
	p.rootPath = rootPath
	p.location.SetText(rootPath)
	p.loadDirectory(".")
}

func (p *workspaceFilesPane) Close() {
	p.cancelOperation()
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
	p.selected = ""
	p.preview.SetText("")
	p.list.Refresh()
	p.updateTreeButtons()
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
	preview := strings.ToValidUTF8(string(data), "�")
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

func (p *workspaceFilesPane) openPreview(entry workspaceFileEntry) {
	if p.ctx == nil || !validWorkspaceRelative(entry.relative) || entry.directory {
		return
	}
	p.cancelOperation()
	workspaceCtx := p.ctx
	ctx, cancel := context.WithCancel(workspaceCtx)
	p.opCancel = cancel
	p.selected = entry.relative
	p.preview.SetText("Loading preview…")
	p.previewRevision++
	workspace, rootPath := p.workspace, p.rootPath
	generation, revision, selected := p.generation, p.previewRevision, p.selected
	reader := p.readPreview
	go func() {
		preview, err := reader(ctx, rootPath, selected)
		p.dispatch(func() {
			if ctx.Err() != nil || p.ctx != workspaceCtx || p.workspace != workspace || p.rootPath != rootPath || p.generation != generation || p.previewRevision != revision || p.selected != selected {
				return
			}
			p.opCancel = nil
			cancel()
			if err != nil {
				p.preview.SetText("Preview unavailable: " + err.Error())
			} else {
				p.preview.SetText(preview)
			}
		})
	}()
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
	p.updateTreeButtons()
}

func (p *workspaceFilesPane) cancelOperation() {
	if p.opCancel != nil {
		p.opCancel()
		p.opCancel = nil
	}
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
