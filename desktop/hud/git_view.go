package hud

import (
	"context"
	"fmt"
	"image/color"
	"slices"
	"strconv"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"github.com/nitecon/amux/worktrees"
)

const (
	gitRowHeight   = 26
	gitLaneWidth   = 14
	gitAuthorWidth = 150
	gitHashWidth   = 70
	gitDateWidth   = 126
	gitListedRefs  = 200
	gitFilePage    = 300
	gitDiffLines   = 2000
	gitReadTimeout = 30 * time.Second

	// gitPending stands in for the hash of the uncommitted-changes row.
	gitPending = "uncommitted"
)

var gitLaneColors = []color.NRGBA{chatCyan, chatIndigo, chatEmerald, chatOrange, chatRose, chatAmber, chatSlate}

// gitReader reads a checkout's references, history, commits and file diffs.
type gitReader interface {
	ReadRepository(context.Context) (worktrees.Repository, error)
	ReadHistory(ctx context.Context, tip string, skip int) ([]worktrees.Commit, error)
	ReadCommit(context.Context, string) (worktrees.CommitDetail, error)
	ReadFileDiff(ctx context.Context, commit string, change worktrees.FileChange) (string, error)
}

// gitGraphRow is one commit's slice of the history graph. An edge runs from
// one lane to another: top edges from the row above to the middle of this
// row, bottom edges from the middle to the row below.
type gitGraphRow struct {
	lane, lanes int
	top, bottom [][2]int
}

// gitGraph lays commits, listed children before parents, out in lanes. A
// commit takes the lane a child reserved for it and passes the lane on to its
// first parent; further parents open lanes of their own.
func gitGraph(commits []worktrees.Commit) []gitGraphRow {
	rows := make([]gitGraphRow, len(commits))
	var lanes []string
	free := func() int {
		lane := slices.Index(lanes, "")
		if lane < 0 {
			lanes = append(lanes, "")
			lane = len(lanes) - 1
		}
		return lane
	}
	for i, commit := range commits {
		row := gitGraphRow{lane: slices.Index(lanes, commit.Hash), lanes: len(lanes)}
		if row.lane < 0 {
			row.lane = free()
		}
		for lane, waiting := range lanes {
			switch waiting {
			case "":
			case commit.Hash:
				row.top = append(row.top, [2]int{lane, row.lane})
				lanes[lane] = ""
			default:
				row.top = append(row.top, [2]int{lane, lane})
				row.bottom = append(row.bottom, [2]int{lane, lane})
			}
		}
		for n, parent := range commit.Parents {
			lane := slices.Index(lanes, parent)
			if lane < 0 {
				lane = row.lane
				if n > 0 || lanes[lane] != "" {
					lane = free()
				}
				lanes[lane] = parent
			}
			row.bottom = append(row.bottom, [2]int{row.lane, lane})
		}
		row.lanes = max(row.lanes, len(lanes))
		for len(lanes) > 0 && lanes[len(lanes)-1] == "" {
			lanes = lanes[:len(lanes)-1]
		}
		rows[i] = row
	}
	return rows
}

// gitRefLabel is a reference drawn beside the commit it points to.
type gitRefLabel struct {
	name   string
	accent color.NRGBA
	text   color.Color
}

// gitRefLabels maps each commit to the references pointing at it.
func gitRefLabels(repo worktrees.Repository) map[string][]gitRefLabel {
	labels := map[string][]gitRefLabel{}
	add := func(refs []worktrees.Ref, accent color.NRGBA, text color.Color) {
		for _, ref := range refs {
			label := gitRefLabel{name: ref.Name, accent: accent, text: text}
			if ref.Full == repo.Head {
				label.accent, label.text = chatCyan, chatCyanText
			}
			labels[ref.Commit] = append(labels[ref.Commit], label)
		}
	}
	add(repo.Branches, chatEmerald, chatEmeraldText)
	add(repo.Remotes, chatIndigo, chatIndigoText)
	add(repo.Tags, chatAmber, chatOrangeText)
	return labels
}

// gitSelectedRef keeps the selected reference while it exists and falls back
// to the default branch.
func gitSelectedRef(repo worktrees.Repository, selected string) string {
	for _, refs := range [][]worktrees.Ref{repo.Branches, repo.Remotes, repo.Tags} {
		if slices.ContainsFunc(refs, func(ref worktrees.Ref) bool { return ref.Full == selected }) {
			return selected
		}
	}
	return repo.Default
}

// gitRemoteGroup is a remote and its fetched branches.
type gitRemoteGroup struct {
	name string
	refs []worktrees.Ref
}

// gitRemoteGroups lists every configured remote, fetched or not, with its
// branches. A branch belongs to the longest remote name that prefixes it, so
// team/upstream/main is a branch of team/upstream and not of team. A branch
// left behind by a removed remote gets a group named by its first segment.
func gitRemoteGroups(repo worktrees.Repository) []gitRemoteGroup {
	var groups []gitRemoteGroup
	for _, name := range repo.RemoteNames {
		groups = append(groups, gitRemoteGroup{name: name})
	}
	for _, ref := range repo.Remotes {
		owner := -1
		for i, group := range groups {
			if strings.HasPrefix(ref.Name, group.name+"/") && (owner < 0 || len(group.name) > len(groups[owner].name)) {
				owner = i
			}
		}
		if owner < 0 {
			name, _, _ := strings.Cut(ref.Name, "/")
			groups = append(groups, gitRemoteGroup{name: name})
			owner = len(groups) - 1
		}
		groups[owner].refs = append(groups[owner].refs, ref)
	}
	return groups
}

// gitRefCommit returns the commit a reference points to in a snapshot.
func gitRefCommit(repo worktrees.Repository, full string) string {
	for _, refs := range [][]worktrees.Ref{repo.Branches, repo.Remotes, repo.Tags} {
		for _, ref := range refs {
			if ref.Full == full {
				return ref.Commit
			}
		}
	}
	return ""
}

func gitShortHash(hash string) string {
	if len(hash) > 8 {
		return hash[:8]
	}
	return hash
}

func gitTime(when time.Time) string {
	if when.IsZero() {
		return ""
	}
	return when.Local().Format("2006-01-02 15:04")
}

// gitView is the Git page: the history of the selected reference as a graph,
// the selected commit below it and the checkout's references on the right.
// Opening one of the commit's files flips the commit pane to that file's diff.
// It only reads the checkout.
type gitView struct {
	browser *Browser
	open    func(checkout string) gitReader

	content    fyne.CanvasObject
	list       *widget.List
	title      *fyne.Container
	status     *canvas.Text
	filter     *widget.Entry
	refs       *fyne.Container
	detail     *fyne.Container
	pane       *fyne.Container // holds the commit, or the diff of one of its files
	commitPane fyne.CanvasObject
	diffOpen   bool
	graphWidth float32

	checkout, selectedRef, selectedCommit string
	tip                                   string // commit the selected reference pointed to when its history was read
	repo                                  worktrees.Repository
	commits                               []worktrees.Commit
	graph                                 []gitGraphRow
	labels                                map[string][]gitRefLabel
	more, loadingMore                     bool // older commits may follow; a read for them is running
	epoch, detailEpoch                    uint64
}

func newGitView(b *Browser) *gitView {
	v := &gitView{browser: b, open: func(checkout string) gitReader { return worktrees.New(checkout) }}
	v.title = container.New(layout.NewCustomPaddedHBoxLayout(6))
	v.status = chatText("", 11, chatDim, fyne.TextStyle{})
	v.detail = container.New(layout.NewCustomPaddedVBoxLayout(6))
	v.refs = container.New(layout.NewCustomPaddedVBoxLayout(10))
	v.filter = widget.NewEntry()
	v.filter.SetPlaceHolder("Filter branches and tags…")
	v.filter.OnChanged = func(string) { v.renderRefs() }
	v.list = widget.NewList(func() int { return len(v.commits) }, v.newRow, v.updateRow)
	v.list.HideSeparators = true
	v.list.OnSelected = v.selectCommit

	refresh := widget.NewButtonWithIcon("Refresh", theme.ViewRefreshIcon(), func() { b.refreshGitView() })
	toolbar := container.NewStack(canvas.NewRectangle(chatPanel), container.New(layout.NewCustomPaddedLayout(4, 4, 10, 10),
		container.NewBorder(nil, nil, v.title, container.NewThemeOverride(refresh, toolbarTheme{Theme: WorkspaceTheme()}),
			container.New(layout.NewCustomPaddedLayout(0, 0, 8, 8), container.NewCenter(v.status)))))
	heading := func(text string) fyne.CanvasObject { return chatText(text, 10, chatDim, fyne.TextStyle{Bold: true}) }
	columns := container.New(&gitRowLayout{view: v, height: 20}, heading("  GRAPH"), container.NewHBox(), heading("DESCRIPTION"), heading("COMMITTER"), heading("COMMIT"), heading("DATE"))
	top := container.New(layout.NewCustomPaddedVBoxLayout(0), toolbar, widget.NewSeparator())
	rows := container.NewHScroll(container.NewBorder(container.NewVBox(columns, widget.NewSeparator()), nil, nil, nil, v.list))
	v.commitPane = container.NewVScroll(container.New(layout.NewCustomPaddedLayout(10, 10, 14, 14), v.detail))
	v.pane = container.NewStack(v.commitPane)
	history := container.NewVSplit(rows, v.pane)
	history.Offset = .6

	title := chatText("REFERENCES", 11, chatBright, fyne.TextStyle{Bold: true})
	paneHeading := container.New(layout.NewCustomPaddedLayout(8, 6, 12, 12), container.New(layout.NewCustomPaddedVBoxLayout(3),
		title, chatText("Click a branch or tag to view its history", 11, chatDim, fyne.TextStyle{})))
	edge := canvas.NewRectangle(chatBorder)
	edge.SetMinSize(fyne.NewSize(1, 0))
	body := container.NewBorder(
		container.NewVBox(paneHeading, widget.NewSeparator(), container.New(layout.NewCustomPaddedLayout(8, 8, 10, 10), v.filter), widget.NewSeparator()),
		nil, nil, nil, container.NewVScroll(container.New(layout.NewCustomPaddedLayout(10, 10, 10, 10), v.refs)))
	pane := container.NewStack(container.NewGridWrap(fyne.NewSize(268, 0)), canvas.NewRectangle(chatBackground), container.NewBorder(nil, nil, edge, nil, body))
	v.content = container.NewStack(canvas.NewRectangle(chatBackground), container.NewBorder(nil, nil, nil, pane, container.NewBorder(top, nil, nil, nil, history)))
	v.show(worktrees.Repository{}, "", nil)
	return v
}

// refreshGitView reads the selected project's checkout into the Git page. A
// hidden page only drops what it shows for another checkout; it reads when it
// is opened.
func (b *Browser) refreshGitView() {
	if b.gitView == nil {
		return
	}
	b.gitView.bind(b.selection.CheckoutPath, b.mainView == "Git")
}

func (v *gitView) bind(checkout string, visible bool) {
	checkout = strings.TrimSpace(checkout)
	if checkout != v.checkout {
		v.checkout, v.selectedRef, v.selectedCommit = checkout, "", ""
		v.epoch++
		v.show(worktrees.Repository{}, "", nil)
	}
	if checkout == "" {
		v.setStatus("Attach a checkout to view Git history.")
		return
	}
	if visible {
		v.load()
	}
}

// load reads the references and the history of the selected one. A read that
// finishes after a newer one started is dropped.
func (v *gitView) load() {
	v.epoch++
	epoch, reader, selected := v.epoch, v.open(v.checkout), v.selectedRef
	v.setStatus("Reading Git history…")
	started := v.browser.launchWithTimeout(gitReadTimeout, func(ctx context.Context) {
		repo, err := reader.ReadRepository(ctx)
		var commits []worktrees.Commit
		if err == nil {
			selected = gitSelectedRef(repo, selected)
			if tip := gitRefCommit(repo, selected); tip != "" {
				commits, err = reader.ReadHistory(ctx, tip, 0)
			}
		}
		v.browser.dispatch(func() {
			if epoch != v.epoch {
				return
			}
			if err != nil {
				v.setStatus("Git history unavailable: " + err.Error())
				return
			}
			v.show(repo, selected, commits)
		})
	})
	if !started {
		v.setStatus("Git history will load when the browser starts.")
	}
}

func (v *gitView) setStatus(text string) {
	v.status.Text = text
	v.status.Refresh()
}

// show draws a repository snapshot and keeps the selected commit selected
// when the history still holds it. Uncommitted changes lead the history of
// the checked-out reference as a row of their own.
func (v *gitView) show(repo worktrees.Repository, selected string, commits []worktrees.Commit) {
	v.repo, v.selectedRef, v.labels = repo, selected, gitRefLabels(repo)
	v.tip = gitRefCommit(repo, selected)
	v.commits, v.more, v.loadingMore = commits, len(commits) >= worktrees.HistoryLimit, false
	if len(repo.Changes) > 0 && selected == repo.Head {
		pending := worktrees.Commit{Hash: gitPending, Subject: fmt.Sprintf("Uncommitted changes (%d)", len(repo.Changes))}
		if repo.HeadCommit != "" {
			pending.Parents = []string{repo.HeadCommit}
		}
		v.commits = append([]worktrees.Commit{pending}, commits...)
	}
	v.layoutGraph()

	v.title.RemoveAll()
	v.title.Add(container.NewCenter(chatText("GIT", 11, chatBright, fyne.TextStyle{Bold: true})))
	for _, refs := range [][]worktrees.Ref{repo.Branches, repo.Remotes, repo.Tags} {
		for _, ref := range refs {
			if ref.Full == selected {
				v.title.Add(container.NewCenter(chatChip(nil, ref.Name, chatIndigoText, tint(chatIndigo, 31), tint(chatIndigo, 82))))
			}
		}
	}
	v.title.Refresh()
	v.showCount()
	v.renderRefs()

	v.detailEpoch++
	v.diffOpen = false
	v.list.UnselectAll()
	v.list.Refresh()
	index := slices.IndexFunc(v.commits, func(commit worktrees.Commit) bool { return commit.Hash == v.selectedCommit })
	if index < 0 {
		v.selectedCommit = ""
		v.showDetail(gitHint("Select a commit to see its author, message and changed files."))
		return
	}
	v.list.Select(index)
}

func gitHint(text string) fyne.CanvasObject {
	hint := widget.NewLabel(text)
	hint.Wrapping = fyne.TextWrapWord
	hint.Importance = widget.LowImportance
	return hint
}

// showDetail fills the commit pane and flips back to it from a file diff.
func (v *gitView) showDetail(objects ...fyne.CanvasObject) {
	v.detail.Objects = objects
	v.detail.Refresh()
	v.diffOpen = false
	v.pane.Objects = []fyne.CanvasObject{v.commitPane}
	v.pane.Refresh()
}

func (v *gitView) selectRef(ref string) {
	v.selectedRef, v.selectedCommit = ref, ""
	v.renderRefs()
	v.load()
}

// gitRowLayout places a history row's graph, reference chips, subject,
// author, hash and date in columns.
type gitRowLayout struct {
	view   *gitView
	height float32
}

func (l *gitRowLayout) MinSize([]fyne.CanvasObject) fyne.Size {
	return fyne.NewSize(l.view.graphWidth+160+gitAuthorWidth+gitHashWidth+gitDateWidth, l.height)
}

func (l *gitRowLayout) Layout(objects []fyne.CanvasObject, size fyne.Size) {
	place := func(object fyne.CanvasObject, x, width float32) {
		height := object.MinSize().Height
		object.Resize(fyne.NewSize(max(width, 0), height))
		object.Move(fyne.NewPos(x, (size.Height-height)/2))
	}
	graph, chips := l.view.graphWidth, objects[1].MinSize().Width
	right := size.Width - gitAuthorWidth - gitHashWidth - gitDateWidth
	objects[0].Resize(fyne.NewSize(graph, size.Height))
	objects[0].Move(fyne.NewPos(0, 0))
	if _, heading := objects[0].(*canvas.Text); heading {
		place(objects[0], 0, graph)
	}
	place(objects[1], graph, chips)
	place(objects[2], graph+chips, right-graph-chips)
	place(objects[3], right, gitAuthorWidth)
	place(objects[4], right+gitAuthorWidth, gitHashWidth)
	place(objects[5], right+gitAuthorWidth+gitHashWidth, gitDateWidth)
}

func (v *gitView) newRow() fyne.CanvasObject {
	subject, author := widget.NewLabel(""), widget.NewLabel("")
	subject.Truncation, author.Truncation = fyne.TextTruncateEllipsis, fyne.TextTruncateEllipsis
	author.Importance = widget.LowImportance
	return container.New(&gitRowLayout{view: v, height: gitRowHeight}, container.NewWithoutLayout(), container.New(layout.NewCustomPaddedHBoxLayout(4)),
		subject, author, chatText("", 11, chatMuted, fyne.TextStyle{Monospace: true}), chatText("", 11, chatDim, fyne.TextStyle{Monospace: true}))
}

func (v *gitView) updateRow(id widget.ListItemID, object fyne.CanvasObject) {
	if id < 0 || id >= len(v.commits) {
		return
	}
	commit, row := v.commits[id], object.(*fyne.Container)
	v.drawGraph(row.Objects[0].(*fyne.Container), v.graph[id], commit.Hash == gitPending)
	chips := row.Objects[1].(*fyne.Container)
	chips.RemoveAll()
	for n, label := range v.labels[commit.Hash] {
		if n == 3 {
			chips.Add(container.NewCenter(chatChip(nil, "+"+strconv.Itoa(len(v.labels[commit.Hash])-n), chatBody, chatRaised, chatBorderStrong)))
			break
		}
		chips.Add(container.NewCenter(chatChip(nil, shorten(label.name, 24), label.text, tint(label.accent, 31), tint(label.accent, 82))))
	}
	subject := row.Objects[2].(*widget.Label)
	subject.TextStyle = fyne.TextStyle{Italic: commit.Hash == gitPending}
	subject.SetText(commit.Subject)
	row.Objects[3].(*widget.Label).SetText(commit.Committer)
	hash, date := row.Objects[4].(*canvas.Text), row.Objects[5].(*canvas.Text)
	hash.Text, date.Text = gitShortHash(commit.Hash), gitTime(commit.Committed)
	if commit.Hash == gitPending {
		hash.Text = ""
	}
	row.Refresh()
	if id == len(v.commits)-1 {
		v.loadMore()
	}
}

// drawGraph draws a row's lanes. Lines reach half the list's row gap past the
// row so the graph is continuous from row to row.
func (v *gitView) drawGraph(cell *fyne.Container, row gitGraphRow, pending bool) {
	gap := theme.Padding() / 2
	x := func(lane int) float32 { return float32(lane)*gitLaneWidth + gitLaneWidth/2 + 4 }
	tone := func(lane int) color.NRGBA { return gitLaneColors[lane%len(gitLaneColors)] }
	const middle = float32(gitRowHeight) / 2
	cell.Objects = cell.Objects[:0]
	edge := func(from, to int, top, bottom float32, lane int) {
		line := canvas.NewLine(tone(lane))
		line.StrokeWidth = 2
		line.Position1, line.Position2 = fyne.NewPos(x(from), top), fyne.NewPos(x(to), bottom)
		cell.Objects = append(cell.Objects, line)
	}
	for _, e := range row.top {
		edge(e[0], e[1], -gap, middle, e[0])
	}
	for _, e := range row.bottom {
		edge(e[0], e[1], middle, gitRowHeight+gap, e[1])
	}
	node := canvas.NewCircle(tone(row.lane))
	if pending {
		node.FillColor, node.StrokeColor, node.StrokeWidth = chatBackground, tone(row.lane), 2
	}
	node.Resize(fyne.NewSquareSize(9))
	node.Move(fyne.NewPos(x(row.lane)-4.5, middle-4.5))
	cell.Objects = append(cell.Objects, node)
}

// selectCommit shows the tapped row: the uncommitted changes directly, a
// commit once it is read. Tapping the row whose file diff is open returns to
// the commit already shown.
func (v *gitView) selectCommit(id widget.ListItemID) {
	if id < 0 || id >= len(v.commits) {
		return
	}
	commit := v.commits[id]
	v.detailEpoch++
	if v.diffOpen && commit.Hash == v.selectedCommit {
		v.showDetail(v.detail.Objects...)
		return
	}
	v.selectedCommit = commit.Hash
	if commit.Hash == gitPending {
		v.showDetail([]fyne.CanvasObject{
			chatText(commit.Subject, 15, chatBright, fyne.TextStyle{Bold: true}),
			chatText("Changes in the checkout that are not committed yet.", 11, chatDim, fyne.TextStyle{}),
			widget.NewSeparator(), gitFileList(v.repo.Changes, v.openDiff),
		}...)
		return
	}
	epoch, reader := v.detailEpoch, v.open(v.checkout)
	v.showDetail(gitHint("Reading commit " + gitShortHash(commit.Hash) + "…"))
	v.browser.launchWithTimeout(gitReadTimeout, func(ctx context.Context) {
		detail, err := reader.ReadCommit(ctx, commit.Hash)
		v.browser.dispatch(func() {
			if epoch != v.detailEpoch {
				return
			}
			if err != nil {
				v.showDetail(gitHint("Commit unavailable: " + err.Error()))
				return
			}
			v.showCommit(detail)
		})
	})
}

func gitField(name string, value fyne.CanvasObject) fyne.CanvasObject {
	label := container.NewGridWrap(fyne.NewSize(92, 18), chatText(name, 10, chatDim, fyne.TextStyle{Bold: true}))
	return container.NewBorder(nil, nil, container.NewCenter(label), nil, value)
}

func gitPerson(name, email string, when time.Time) fyne.CanvasObject {
	return container.New(layout.NewCustomPaddedHBoxLayout(8),
		chatText(name, 12, chatBright, fyne.TextStyle{Bold: true}),
		chatText("<"+email+">", 12, chatBody, fyne.TextStyle{}),
		chatText(gitTime(when), 11, chatMuted, fyne.TextStyle{Monospace: true}))
}

func (v *gitView) showCommit(detail worktrees.CommitDetail) {
	subject := wrappedLabel(detail.Subject)
	subject.TextStyle = fyne.TextStyle{Bold: true}
	objects := []fyne.CanvasObject{subject}
	if labels := v.labels[detail.Hash]; len(labels) > 0 {
		chips := container.New(layout.NewCustomPaddedHBoxLayout(4))
		for _, label := range labels {
			chips.Add(chatChip(nil, label.name, label.text, tint(label.accent, 31), tint(label.accent, 82)))
		}
		objects = append(objects, container.NewHScroll(chips))
	}
	objects = append(objects, gitField("AUTHOR", gitPerson(detail.Author, detail.AuthorEmail, detail.Authored)))
	if detail.Committer != detail.Author || detail.CommitterEmail != detail.AuthorEmail || !detail.Committed.Equal(detail.Authored) {
		objects = append(objects, gitField("COMMITTER", gitPerson(detail.Committer, detail.CommitterEmail, detail.Committed)))
	}
	objects = append(objects, gitField("COMMIT", selectableLabel(detail.Hash)))
	if len(detail.Parents) > 0 {
		parents := make([]string, len(detail.Parents))
		for i, parent := range detail.Parents {
			parents[i] = gitShortHash(parent)
		}
		objects = append(objects, gitField("PARENTS", chatText(strings.Join(parents, "  "), 12, chatBody, fyne.TextStyle{Monospace: true})))
	}
	if body := strings.TrimSpace(strings.TrimPrefix(detail.Message, detail.Subject)); body != "" {
		objects = append(objects, widget.NewSeparator(), wrappedLabel(body))
	}
	files := "files"
	if len(detail.Files) == 1 {
		files = "file"
	}
	summary := container.New(layout.NewCustomPaddedHBoxLayout(8),
		chatText(fmt.Sprintf("%d %s changed", len(detail.Files), files), 11, chatBright, fyne.TextStyle{Bold: true}),
		chatText("+"+strconv.Itoa(detail.Insertions), 11, chatEmeraldText, fyne.TextStyle{Monospace: true}),
		chatText("−"+strconv.Itoa(detail.Deletions), 11, chatRoseText, fyne.TextStyle{Monospace: true}))
	objects = append(objects, widget.NewSeparator(), summary)
	v.showDetail(append(objects, gitFileList(detail.Files, v.openDiff))...)
}

// gitFileList lists changed files, each led by its status, a page at a time:
// a button under the last row adds the next page. Tapping a file opens it.
func gitFileList(files []worktrees.FileChange, open func(worktrees.FileChange)) fyne.CanvasObject {
	list := container.New(layout.NewCustomPaddedVBoxLayout(6))
	var add func(from int)
	add = func(from int) {
		end := min(from+gitFilePage, len(files))
		for _, file := range files[from:end] {
			path := widget.NewLabel(gitChangePath(file))
			path.Truncation = fyne.TextTruncateEllipsis
			list.Add(newTapSurface(canvas.NewRectangle(color.Transparent), container.NewBorder(nil, nil, container.NewCenter(gitStatusChip(file.Status)), nil, path), func() {
				if open != nil {
					open(file)
				}
			}))
		}
		if end < len(files) {
			var next *widget.Button
			next = widget.NewButton(fmt.Sprintf("Show more files (%d left)", len(files)-end), func() {
				list.Remove(next)
				add(end)
			})
			list.Add(next)
		}
		list.Refresh()
	}
	add(0)
	return list
}

// gitChangePath names a changed file, a renamed one with where it came from.
func gitChangePath(change worktrees.FileChange) string {
	if change.From != "" {
		return change.From + " → " + change.Path
	}
	return change.Path
}

// gitStatusChip is a file's Git status letters in the color of the change.
func gitStatusChip(status string) fyne.CanvasObject {
	accent, text := chatSlate, color.Color(chatSlateText)
	switch status[:min(len(status), 1)] {
	case "A":
		accent, text = chatEmerald, chatEmeraldText
	case "D":
		accent, text = chatRose, chatRoseText
	case "M":
		accent, text = chatAmber, chatOrangeText
	case "R", "C":
		accent, text = chatIndigo, chatIndigoText
	}
	return container.NewGridWrap(fyne.NewSize(30, 18), chatChip(nil, status, text, tint(accent, 31), tint(accent, 82)))
}

// openDiff flips the commit pane to the diff of one of the selected commit's
// files. Back, or a tap on any history row, returns to the commit; the row is
// unselected meanwhile so that a tap on it counts too.
func (v *gitView) openDiff(change worktrees.FileChange) {
	commit := v.selectedCommit
	v.detailEpoch++
	epoch, reader := v.detailEpoch, v.open(v.checkout)
	back := widget.NewButtonWithIcon("Back", theme.NavigateBackIcon(), func() {
		v.list.Select(slices.IndexFunc(v.commits, func(c worktrees.Commit) bool { return c.Hash == v.selectedCommit }))
	})
	path := widget.NewLabel(gitChangePath(change))
	path.Truncation = fyne.TextTruncateEllipsis
	path.TextStyle = fyne.TextStyle{Bold: true}
	revision := gitShortHash(commit)
	if commit == gitPending {
		commit, revision = "", "uncommitted"
	}
	header := container.NewBorder(nil, nil, container.NewHBox(back, container.NewCenter(gitStatusChip(change.Status))),
		container.NewCenter(chatText(revision, 11, chatMuted, fyne.TextStyle{Monospace: true})), path)
	body := container.NewStack(container.New(layout.NewCustomPaddedLayout(10, 10, 14, 14), gitHint("Reading diff…")))
	v.pane.Objects = []fyne.CanvasObject{container.NewBorder(
		container.NewVBox(container.New(layout.NewCustomPaddedLayout(4, 4, 10, 14), header), widget.NewSeparator()), nil, nil, nil, body)}
	v.pane.Refresh()
	v.diffOpen = true
	v.list.UnselectAll()
	v.browser.launchWithTimeout(gitReadTimeout, func(ctx context.Context) {
		diff, err := reader.ReadFileDiff(ctx, commit, change)
		v.browser.dispatch(func() {
			if epoch != v.detailEpoch {
				return
			}
			switch {
			case err != nil:
				body.Objects = []fyne.CanvasObject{container.New(layout.NewCustomPaddedLayout(10, 10, 14, 14), gitHint("Diff unavailable: "+err.Error()))}
			case strings.TrimSpace(diff) == "":
				body.Objects = []fyne.CanvasObject{container.New(layout.NewCustomPaddedLayout(10, 10, 14, 14), gitHint("No changes to show for this file."))}
			default:
				body.Objects = []fyne.CanvasObject{container.NewScroll(container.New(layout.NewCustomPaddedLayout(6, 6, 10, 10), gitDiffRows(diff)))}
			}
			body.Refresh()
		})
	})
}

// gitDiffRows draws a patch a line to a row: added lines green, removed
// lines red, hunk headers cyan and everything before a file's first hunk
// dimmed. A patch longer than gitDiffLines is cut there.
func gitDiffRows(diff string) *fyne.Container {
	lines := strings.Split(strings.TrimRight(strings.ReplaceAll(diff, "\r\n", "\n"), "\n"), "\n")
	if len(lines) > gitDiffLines {
		lines = append(lines[:gitDiffLines], fmt.Sprintf("… %d more lines not shown", len(lines)-gitDiffLines))
	}
	rows := make([]fyne.CanvasObject, len(lines))
	for i, kind := range gitDiffKinds(lines) {
		tone, fill := color.Color(chatBody), color.Color(color.Transparent)
		switch kind {
		case '+':
			tone, fill = chatEmeraldText, tint(chatEmerald, 31)
		case '-':
			tone, fill = chatRoseText, tint(chatRose, 31)
		case '@':
			tone = chatCyanText
		case '#':
			tone = chatMuted
		}
		// A row keeps its height when the line is empty.
		line := chatText(strings.ReplaceAll(lines[i], "\t", "    ")+" ", 12, tone, fyne.TextStyle{Monospace: true})
		rows[i] = container.NewStack(canvas.NewRectangle(fill), line)
	}
	return container.New(layout.NewCustomPaddedVBoxLayout(0), rows...)
}

// gitDiffKinds classifies patch lines: '+' added, '-' removed, '@' a hunk
// header, '#' other patch metadata and ' ' context. The +++ and --- lines
// that name a file come before its first hunk and are metadata.
func gitDiffKinds(lines []string) []byte {
	kinds, hunk := make([]byte, len(lines)), false
	for i, line := range lines {
		switch {
		case strings.HasPrefix(line, "@@"):
			kinds[i], hunk = '@', true
		case strings.HasPrefix(line, "diff --git "):
			kinds[i], hunk = '#', false
		case !hunk || strings.HasPrefix(line, "\\"), strings.HasPrefix(line, "…"):
			kinds[i] = '#'
		case strings.HasPrefix(line, "+"):
			kinds[i] = '+'
		case strings.HasPrefix(line, "-"):
			kinds[i] = '-'
		default:
			kinds[i] = ' '
		}
	}
	return kinds
}

// layoutGraph lays the loaded commits out in lanes and sizes the graph column
// so every lane has a position of its own. A graph too wide for the page
// scrolls sideways with its rows.
func (v *gitView) layoutGraph() {
	v.graph = gitGraph(v.commits)
	lanes := 1
	for _, row := range v.graph {
		lanes = max(lanes, row.lanes)
	}
	v.graphWidth = float32(lanes)*gitLaneWidth + 12
}

// loaded counts the commits read so far, without the uncommitted-changes row.
func (v *gitView) loaded() int {
	if len(v.commits) > 0 && v.commits[0].Hash == gitPending {
		return len(v.commits) - 1
	}
	return len(v.commits)
}

func (v *gitView) showCount() {
	count := v.loaded()
	switch {
	case v.checkout == "":
		v.setStatus("Attach a checkout to view Git history.")
	case v.more:
		v.setStatus(fmt.Sprintf("%d commits loaded — scroll down for older ones", count))
	case count == 1:
		v.setStatus("1 commit")
	case count == 0 && len(v.repo.Changes) == 0:
		v.setStatus("No commits yet")
	default:
		v.setStatus(fmt.Sprintf("%d commits", count))
	}
}

// loadMore reads the next batch of older commits when the last loaded row
// comes into view, and extends the graph with it. Every batch starts from the
// commit the first one was read from, so a branch that moves meanwhile neither
// repeats nor skips rows.
func (v *gitView) loadMore() {
	if !v.more || v.loadingMore {
		return
	}
	epoch, reader, tip, skip := v.epoch, v.open(v.checkout), v.tip, v.loaded()
	v.loadingMore = v.browser.launchWithTimeout(gitReadTimeout, func(ctx context.Context) {
		commits, err := reader.ReadHistory(ctx, tip, skip)
		v.browser.dispatch(func() {
			if epoch != v.epoch {
				return
			}
			v.loadingMore = false
			if err != nil {
				// The next refresh retries; rows already shown stay.
				v.more = false
				v.setStatus("Older commits unavailable: " + err.Error())
				return
			}
			v.commits, v.more = append(v.commits, commits...), len(commits) >= worktrees.HistoryLimit
			v.layoutGraph()
			v.showCount()
			v.list.Refresh()
		})
	})
}

// renderRefs draws the branches, each remote's branches and the tags whose
// name contains the filter.
func (v *gitView) renderRefs() {
	query := strings.ToLower(strings.TrimSpace(v.filter.Text))
	v.refs.RemoveAll()
	section := func(title, prefix, empty string, refs []worktrees.Ref) {
		rows := container.New(layout.NewCustomPaddedVBoxLayout(4))
		shown := 0
		for _, ref := range refs {
			if !strings.Contains(strings.ToLower(ref.Name), query) {
				continue
			}
			if shown++; shown <= gitListedRefs {
				rows.Add(v.refRow(ref, strings.TrimPrefix(ref.Name, prefix)))
			}
		}
		if shown == 0 {
			if empty == "" || query != "" {
				return
			}
			rows.Add(chatText(empty, 11, chatDim, fyne.TextStyle{}))
		}
		if shown > gitListedRefs {
			rows.Add(chatText(fmt.Sprintf("%d more — filter to find them", shown-gitListedRefs), 11, chatDim, fyne.TextStyle{}))
		}
		header := container.NewBorder(nil, nil, nil,
			container.NewCenter(chatText(strconv.Itoa(shown), 10, chatMuted, fyne.TextStyle{Monospace: true})),
			chatText(shorten(title, 28), 12, chatBright, fyne.TextStyle{Bold: true}))
		v.refs.Add(container.NewStack(chatSurface(chatPanel, chatBorder, 8), container.New(layout.NewCustomPaddedVBoxLayout(0),
			container.New(layout.NewCustomPaddedLayout(8, 8, 10, 10), header), widget.NewSeparator(),
			container.New(layout.NewCustomPaddedLayout(6, 6, 6, 6), rows))))
	}
	// The checked-out and default branches lead the others.
	branches := slices.Clone(v.repo.Branches)
	slices.SortStableFunc(branches, func(a, b worktrees.Ref) int {
		lead := func(ref worktrees.Ref) int {
			switch ref.Full {
			case v.repo.Head:
				return 0
			case v.repo.Default:
				return 1
			}
			return 2
		}
		return lead(a) - lead(b)
	})
	section("BRANCHES", "", "", branches)
	for _, remote := range gitRemoteGroups(v.repo) {
		section("REMOTE · "+remote.name, remote.name+"/", "No fetched branches", remote.refs)
	}
	section("TAGS", "", "", v.repo.Tags)
	if len(v.refs.Objects) == 0 {
		message := "No branches or tags."
		if query != "" {
			message = "No branches or tags match “" + strings.TrimSpace(v.filter.Text) + "”."
		}
		v.refs.Add(gitHint(message))
	}
	v.refs.Refresh()
}

func (v *gitView) refRow(ref worktrees.Ref, name string) fyne.CanvasObject {
	fill, stroke, tone := color.Color(color.Transparent), color.Color(color.Transparent), chatBody
	if ref.Full == v.selectedRef {
		fill, stroke, tone = tint(chatIndigo, 46), tint(chatIndigo, 140), chatBright
	}
	trail := container.New(layout.NewCustomPaddedHBoxLayout(4))
	if ref.Full == v.repo.Head {
		trail.Add(container.NewCenter(chatChip(nil, "HEAD", chatCyanText, tint(chatCyan, 31), tint(chatCyan, 82))))
	}
	if ref.Full == v.repo.Default {
		trail.Add(container.NewCenter(chatChip(nil, "default", chatBody, chatRaised, chatBorderStrong)))
	}
	limit := 30 - 6*len(trail.Objects)
	text := container.New(layout.NewCustomPaddedVBoxLayout(1), chatText(shorten(name, limit), 12, tone, fyne.TextStyle{}),
		chatText(gitShortHash(ref.Commit), 10, chatDim, fyne.TextStyle{Monospace: true}))
	return newTapSurface(chatSurface(fill, stroke, 6), container.New(layout.NewCustomPaddedLayout(6, 6, 8, 8),
		container.NewBorder(nil, nil, nil, trail, text)), func() { v.selectRef(ref.Full) })
}
