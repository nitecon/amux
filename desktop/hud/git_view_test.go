package hud

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	fynetest "fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
	"github.com/nitecon/amux/worktrees"
)

// fakeGitReader serves a fixed repository. A read waits for hold to close.
type fakeGitReader struct {
	mu      sync.Mutex
	repo    worktrees.Repository
	history map[string][]worktrees.Commit
	err     error
	hold    chan struct{}
}

func (r *fakeGitReader) ReadRepository(ctx context.Context) (worktrees.Repository, error) {
	r.mu.Lock()
	repo, err, hold := r.repo, r.err, r.hold
	r.mu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
			return worktrees.Repository{}, ctx.Err()
		}
	}
	return repo, err
}

func (r *fakeGitReader) ReadHistory(_ context.Context, tip string, skip int) ([]worktrees.Commit, error) {
	commits := r.history[tip]
	commits = commits[min(skip, len(commits)):]
	return commits[:min(len(commits), worktrees.HistoryLimit)], nil
}

func (r *fakeGitReader) ReadCommit(_ context.Context, hash string) (worktrees.CommitDetail, error) {
	for _, commits := range r.history {
		for _, commit := range commits {
			if commit.Hash == hash {
				return worktrees.CommitDetail{Commit: commit, Author: "Linus", AuthorEmail: "linus@example.test", Authored: time.Unix(50, 0),
					Message: commit.Subject + "\n\nExplains the change.", Files: []worktrees.FileChange{{Status: "M", Path: "desktop/main.go"}}, Insertions: 4, Deletions: 2}, nil
			}
		}
	}
	return worktrees.CommitDetail{}, errors.New("unknown commit")
}

func (r *fakeGitReader) ReadFileDiff(_ context.Context, commit string, change worktrees.FileChange) (string, error) {
	if change.Path == "broken.txt" {
		return "", errors.New("unreadable")
	}
	return "diff --git a/" + change.Path + " b/" + change.Path + "\n--- a/" + change.Path + "\n+++ b/" + change.Path + "\n@@ -1 +1 @@ " + commit + "\n-old\n+new\n", nil
}

func gitFixture() *fakeGitReader {
	base := worktrees.Commit{Hash: "base0000000", Committer: "Ada", CommitterEmail: "ada@example.test", Committed: time.Unix(100, 0), Subject: "Base"}
	side := worktrees.Commit{Hash: "side0000000", Parents: []string{base.Hash}, Committer: "Grace", CommitterEmail: "grace@example.test", Committed: time.Unix(200, 0), Subject: "Side work"}
	tip := worktrees.Commit{Hash: "tip00000000", Parents: []string{base.Hash}, Committer: "Ada", CommitterEmail: "ada@example.test", Committed: time.Unix(300, 0), Subject: "Tip"}
	return &fakeGitReader{
		repo: worktrees.Repository{
			Head: "refs/heads/main", HeadCommit: tip.Hash, Default: "refs/heads/main",
			RemoteNames: []string{"origin", "upstream", "backup"},
			Branches:    []worktrees.Ref{{Name: "feature", Full: "refs/heads/feature", Commit: side.Hash}, {Name: "main", Full: "refs/heads/main", Commit: tip.Hash}},
			Remotes:     []worktrees.Ref{{Name: "origin/main", Full: "refs/remotes/origin/main", Commit: base.Hash}, {Name: "upstream/main", Full: "refs/remotes/upstream/main", Commit: base.Hash}},
			Tags:        []worktrees.Ref{{Name: "v1.0.0", Full: "refs/tags/v1.0.0", Commit: base.Hash}},
			Changes:     []worktrees.FileChange{{Status: "??", Path: "pending.txt"}},
		},
		history: map[string][]worktrees.Commit{tip.Hash: {tip, base}, side.Hash: {side, base}, base.Hash: {base}},
	}
}

// gitTexts collects the text drawn under an object.
func gitTexts(object fyne.CanvasObject) []string {
	switch value := object.(type) {
	case *canvas.Text:
		return []string{value.Text}
	case *widget.Label:
		return []string{value.Text}
	case *tapSurface:
		return gitTexts(value.content)
	case *container.Scroll:
		return gitTexts(value.Content)
	case *fyne.Container:
		var texts []string
		for _, child := range value.Objects {
			texts = append(texts, gitTexts(child)...)
		}
		return texts
	}
	return nil
}

func TestGitGraph(t *testing.T) {
	commit := func(hash string, parents ...string) worktrees.Commit {
		return worktrees.Commit{Hash: hash, Parents: parents}
	}
	tests := []struct {
		name    string
		commits []worktrees.Commit
		want    []gitGraphRow
	}{
		{name: "no commits", want: []gitGraphRow{}},
		{name: "linear history", commits: []worktrees.Commit{commit("c", "b"), commit("b", "a"), commit("a")}, want: []gitGraphRow{
			{lanes: 1, bottom: [][2]int{{0, 0}}},
			{lanes: 1, top: [][2]int{{0, 0}}, bottom: [][2]int{{0, 0}}},
			{lanes: 1, top: [][2]int{{0, 0}}},
		}},
		{name: "merge of a side branch", commits: []worktrees.Commit{commit("m", "b", "s"), commit("s", "a"), commit("b", "a"), commit("a")}, want: []gitGraphRow{
			{lanes: 2, bottom: [][2]int{{0, 0}, {0, 1}}},
			{lane: 1, lanes: 2, top: [][2]int{{0, 0}, {1, 1}}, bottom: [][2]int{{0, 0}, {1, 1}}},
			{lanes: 2, top: [][2]int{{0, 0}, {1, 1}}, bottom: [][2]int{{1, 1}, {0, 1}}},
			{lane: 1, lanes: 2, top: [][2]int{{1, 1}}},
		}},
		{name: "uncommitted changes above the head", commits: []worktrees.Commit{commit(gitPending, "b"), commit("b")}, want: []gitGraphRow{
			{lanes: 1, bottom: [][2]int{{0, 0}}},
			{lanes: 1, top: [][2]int{{0, 0}}},
		}},
		{name: "history cut before a parent", commits: []worktrees.Commit{commit("c", "b"), commit("x", "y")}, want: []gitGraphRow{
			{lanes: 1, bottom: [][2]int{{0, 0}}},
			{lane: 1, lanes: 2, top: [][2]int{{0, 0}}, bottom: [][2]int{{0, 0}, {1, 1}}},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := gitGraph(tt.commits); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("gitGraph(%v)\n Recv: %#v\n Want %#v", tt.commits, got, tt.want)
			}
		})
	}
}

func TestGitSelectedRef(t *testing.T) {
	repo := gitFixture().repo
	tests := []struct{ name, selected, want string }{
		{name: "nothing selected opens the default branch", want: "refs/heads/main"},
		{name: "selected branch", selected: "refs/heads/feature", want: "refs/heads/feature"},
		{name: "selected remote branch", selected: "refs/remotes/upstream/main", want: "refs/remotes/upstream/main"},
		{name: "selected tag", selected: "refs/tags/v1.0.0", want: "refs/tags/v1.0.0"},
		{name: "deleted branch falls back to the default", selected: "refs/heads/gone", want: "refs/heads/main"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := gitSelectedRef(repo, tt.selected); got != tt.want {
				t.Errorf("gitSelectedRef(%q)\n Recv: %#v\n Want %#v", tt.selected, got, tt.want)
			}
		})
	}
}

func TestBrowserGitViewShowsHistoryReferencesAndCommit(t *testing.T) {
	fixture := startEditorBrowser(t, func(next http.Handler) http.Handler { return next })
	b, reader := fixture.browser, gitFixture()
	view := b.gitView
	opened := make(chan string, 8)
	view.open = func(checkout string) gitReader {
		opened <- checkout
		return reader
	}
	checkout := t.TempDir()
	workspace := b.activeWorkspaceID
	if !b.bindWorkspaceCheckoutWithOrigin(workspace, b.workspaceBindingGeneration[workspace], "demo", checkout, nil) {
		t.Fatal("attach fixture checkout")
	}
	if len(opened) != 0 || view.checkout != checkout {
		t.Fatalf("hidden Git view read the checkout: reads=%d checkout=%q", len(opened), view.checkout)
	}
	b.setMainView("Git")
	waitBrowser(t, fixture.callbacks, func() bool { return len(view.commits) == 3 })
	if got := <-opened; got != checkout {
		t.Errorf("read checkout\n Recv: %#v\n Want %#v", got, checkout)
	}
	if view.selectedRef != "refs/heads/main" || view.commits[0].Hash != gitPending || view.commits[1].Subject != "Tip" || view.status.Text != "2 commits" {
		t.Fatalf("default history: ref=%q commits=%+v status=%q", view.selectedRef, view.commits, view.status.Text)
	}
	references := strings.Join(gitTexts(view.refs), "|")
	for _, want := range []string{"BRANCHES", "feature", "HEAD", "default", "REMOTE · origin", "REMOTE · upstream", "REMOTE · backup", "No fetched branches", "TAGS", "v1.0.0"} {
		if !strings.Contains(references, want) {
			t.Errorf("references\n Recv: %#v\n Want %#v", references, want)
		}
	}

	view.list.Select(0)
	if changes := strings.Join(gitTexts(view.detail), "|"); !strings.Contains(changes, "Uncommitted changes (1)") || !strings.Contains(changes, "pending.txt") {
		t.Errorf("uncommitted detail\n Recv: %#v\n Want %#v", changes, "pending.txt")
	}
	view.list.Select(1)
	waitBrowser(t, fixture.callbacks, func() bool { return slices.Contains(gitTexts(view.detail), "desktop/main.go") })
	detail := strings.Join(gitTexts(view.detail), "|")
	for _, want := range []string{"Tip", "Ada", "<ada@example.test>", "Linus", "<linus@example.test>", "tip00000000", "base0000", "Explains the change.", "1 file changed", "+4", "−2"} {
		if !strings.Contains(detail, want) {
			t.Errorf("commit detail\n Recv: %#v\n Want %#v", detail, want)
		}
	}

	view.filter.SetText("feat")
	rows := tapSurfaces(view.refs)
	if len(rows) != 1 {
		t.Fatalf("filtered references\n Recv: %#v\n Want %#v", len(rows), 1)
	}
	rows[0].Tapped(nil)
	waitBrowser(t, fixture.callbacks, func() bool { return len(view.commits) == 2 && view.commits[0].Subject == "Side work" })
	if view.selectedRef != "refs/heads/feature" || view.selectedCommit != "" {
		t.Errorf("selected reference\n Recv: %#v, commit %#v\n Want %#v", view.selectedRef, view.selectedCommit, "refs/heads/feature")
	}

	// A commit that is still in the history stays selected across a refresh.
	view.list.Select(1)
	waitBrowser(t, fixture.callbacks, func() bool { return slices.Contains(gitTexts(view.detail), "desktop/main.go") })
	b.refreshGitView()
	waitBrowser(t, fixture.callbacks, func() bool { return view.status.Text == "2 commits" })
	if view.selectedCommit != "base0000000" {
		t.Errorf("selected commit after refresh\n Recv: %#v\n Want %#v", view.selectedCommit, "base0000000")
	}
}

func TestGitViewDropsReadsForAnotherCheckout(t *testing.T) {
	fixture := startEditorBrowser(t, func(next http.Handler) http.Handler { return next })
	view, reader := fixture.browser.gitView, gitFixture()
	reader.hold = make(chan struct{})
	view.open = func(string) gitReader { return reader }
	view.bind("/first", true)
	view.bind("", true)
	close(reader.hold)
	fixture.callbacks.wait(200*time.Millisecond, func() bool { return len(view.commits) > 0 })
	if len(view.commits) != 0 || view.status.Text != "Attach a checkout to view Git history." {
		t.Fatalf("stale read replaced the view: commits=%d status=%q", len(view.commits), view.status.Text)
	}

	reader.mu.Lock()
	reader.hold, reader.err = nil, errors.New("not a checkout")
	reader.mu.Unlock()
	view.bind("/second", true)
	waitBrowser(t, fixture.callbacks, func() bool { return view.status.Text == "Git history unavailable: not a checkout" })
}

func TestGitViewLoadsOlderCommitsWhenTheLastRowShows(t *testing.T) {
	fixture := startEditorBrowser(t, func(next http.Handler) http.Handler { return next })
	view, reader := fixture.browser.gitView, gitFixture()
	total := worktrees.HistoryLimit + 2
	commits := make([]worktrees.Commit, total)
	for i := range commits {
		commits[i] = worktrees.Commit{Hash: "c" + strconv.Itoa(i), Subject: "Commit " + strconv.Itoa(i)}
		if i+1 < total {
			commits[i].Parents = []string{"c" + strconv.Itoa(i+1)}
		}
	}
	reader.repo.Changes, reader.history["tip00000000"] = nil, commits
	view.open = func(string) gitReader { return reader }
	view.bind("/checkout", true)
	waitBrowser(t, fixture.callbacks, func() bool { return len(view.commits) == worktrees.HistoryLimit })
	if !view.more || view.status.Text != "1000 commits loaded — scroll down for older ones" {
		t.Fatalf("first batch: more=%v status=%q", view.more, view.status.Text)
	}
	// The branch moves before the next batch; paging stays on the commit first read.
	reader.mu.Lock()
	reader.repo.Branches[1].Commit = "moved"
	reader.mu.Unlock()
	view.updateRow(len(view.commits)-1, view.newRow())
	waitBrowser(t, fixture.callbacks, func() bool { return len(view.commits) == total })
	last := view.graph[total-1]
	if view.more || view.status.Text != "1002 commits" || view.commits[total-1].Hash != commits[total-1].Hash || !reflect.DeepEqual(last.top, [][2]int{{0, 0}}) || last.bottom != nil {
		t.Fatalf("older batch: more=%v status=%q last=%+v graph=%+v", view.more, view.status.Text, view.commits[total-1], last)
	}
}

func TestGitFileListPagesThroughEveryFile(t *testing.T) {
	fynetest.NewApp()
	files := make([]worktrees.FileChange, 2*gitFilePage+1)
	for i := range files {
		files[i] = worktrees.FileChange{Status: "M", Path: "file" + strconv.Itoa(i)}
	}
	list := gitFileList(files, nil).(*fyne.Container)
	tests := []struct {
		name      string
		wantFiles int
		wantMore  string
	}{
		{name: "first page", wantFiles: gitFilePage, wantMore: "Show more files (301 left)"},
		{name: "second page", wantFiles: 2 * gitFilePage, wantMore: "Show more files (1 left)"},
		{name: "last file", wantFiles: 2*gitFilePage + 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			next, _ := list.Objects[len(list.Objects)-1].(*widget.Button)
			files, more := len(list.Objects), ""
			if next != nil {
				files, more = files-1, next.Text
			}
			if files != tt.wantFiles || more != tt.wantMore {
				t.Errorf("gitFileList page\n Recv: %#v files, %#v\n Want %#v files, %#v", files, more, tt.wantFiles, tt.wantMore)
			}
			if next != nil {
				fynetest.Tap(next)
			}
		})
	}
	if texts := gitTexts(list); !slices.Contains(texts, "file600") {
		t.Errorf("listed files\n Recv: %#v\n Want %#v", len(texts), "file600")
	}
}

func TestGitChangePath(t *testing.T) {
	tests := []struct {
		name   string
		change worktrees.FileChange
		want   string
	}{
		{name: "changed file", change: worktrees.FileChange{Status: "M", Path: "main.go"}, want: "main.go"},
		{name: "renamed file", change: worktrees.FileChange{Status: "R", Path: "new.go", From: "old.go"}, want: "old.go → new.go"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := gitChangePath(tt.change); got != tt.want {
				t.Errorf("gitChangePath(%+v)\n Recv: %#v\n Want %#v", tt.change, got, tt.want)
			}
		})
	}
}

func TestGitDiffKinds(t *testing.T) {
	tests := []struct {
		name  string
		lines []string
		want  string
	}{
		{name: "file header is metadata", lines: []string{"diff --git a/f b/f", "index 1..2 100644", "--- a/f", "+++ b/f"}, want: "####"},
		{name: "hunk", lines: []string{"--- a/f", "+++ b/f", "@@ -1,2 +1,2 @@", " same", "-old", "+new", "\\ No newline at end of file"}, want: "##@ -+#"},
		{name: "removed line that looks like a header", lines: []string{"@@ -1 +1 @@", "--- a", "+++ b"}, want: "@-+"},
		{name: "second file starts over", lines: []string{"@@ -1 +1 @@", "+new", "diff --git a/g b/g", "+++ b/g", "@@ -1 +0,0 @@", "-old"}, want: "@+##@-"},
		{name: "cut marker", lines: []string{"@@ -1 +1 @@", "+new", "… 3 more lines not shown"}, want: "@+#"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := string(gitDiffKinds(tt.lines)); got != tt.want {
				t.Errorf("gitDiffKinds(%q)\n Recv: %#v\n Want %#v", tt.lines, got, tt.want)
			}
		})
	}
}

func TestGitDiffRowsCutALongPatch(t *testing.T) {
	fynetest.NewApp()
	tests := []struct {
		name     string
		lines    int
		wantRows int
		wantLast string
	}{
		{name: "short patch", lines: 3, wantRows: 3, wantLast: "+line "},
		{name: "long patch", lines: gitDiffLines + 7, wantRows: gitDiffLines + 1, wantLast: "… 7 more lines not shown "},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			texts := gitTexts(gitDiffRows(strings.Repeat("+line\r\n", tt.lines)))
			if got := texts[len(texts)-1]; len(texts) != tt.wantRows || got != tt.wantLast {
				t.Errorf("gitDiffRows(%d lines)\n Recv: %#v rows, %#v\n Want %#v rows, %#v", tt.lines, len(texts), got, tt.wantRows, tt.wantLast)
			}
		})
	}
}

// gitDiffText returns what the view's pane shows, a line to a row.
func gitDiffText(view *gitView) string {
	return strings.Join(gitTexts(view.pane), "\n")
}

func TestGitViewFlipsBetweenACommitAndAFileDiff(t *testing.T) {
	fixture := startEditorBrowser(t, func(next http.Handler) http.Handler { return next })
	view, reader := fixture.browser.gitView, gitFixture()
	reader.repo.Changes = append(reader.repo.Changes, worktrees.FileChange{Status: "M", Path: "broken.txt"})
	view.open = func(string) gitReader { return reader }
	view.bind("/checkout", true)
	waitBrowser(t, fixture.callbacks, func() bool { return len(view.commits) == 3 })
	openFile := func(row int, path string) {
		t.Helper()
		view.list.Select(row)
		waitBrowser(t, fixture.callbacks, func() bool { return slices.Contains(gitTexts(view.detail), path) })
		for _, file := range tapSurfaces(view.detail) {
			if slices.Contains(gitTexts(file), path) {
				file.Tapped(nil)
				return
			}
		}
		t.Fatalf("no file row for %q", path)
	}
	back := func() *widget.Button {
		var find func(fyne.CanvasObject) *widget.Button
		find = func(object fyne.CanvasObject) *widget.Button {
			switch value := object.(type) {
			case *widget.Button:
				return value
			case *fyne.Container:
				for _, child := range value.Objects {
					if button := find(child); button != nil {
						return button
					}
				}
			}
			return nil
		}
		return find(view.pane)
	}
	tests := []struct {
		name     string
		row      int
		path     string
		wantDiff string
		leave    func()
		wantHash string
	}{
		{name: "back returns to the commit", row: 1, path: "desktop/main.go", wantDiff: "@@ -1 +1 @@ tip00000000 \n-old \n+new ", wantHash: "tip00000000", leave: func() { fynetest.Tap(back()) }},
		{name: "the same row returns to the commit", row: 1, path: "desktop/main.go", wantDiff: "+++ b/desktop/main.go", wantHash: "tip00000000", leave: func() { view.list.Select(1) }},
		{name: "another row shows its commit", row: 1, path: "desktop/main.go", wantDiff: "+new", wantHash: "base0000000", leave: func() { view.list.Select(2) }},
		{name: "uncommitted file", row: 0, path: "pending.txt", wantDiff: "@@ -1 +1 @@  \n-old ", wantHash: gitPending, leave: func() { view.list.Select(0) }},
		{name: "unreadable diff", row: 0, path: "broken.txt", wantDiff: "Diff unavailable: unreadable", wantHash: gitPending, leave: func() { view.list.Select(0) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			openFile(tt.row, tt.path)
			waitBrowser(t, fixture.callbacks, func() bool { return strings.Contains(gitDiffText(view), tt.wantDiff) })
			if got := gitDiffText(view); !view.diffOpen || !strings.Contains(got, tt.path) || view.pane.Objects[0] == view.commitPane {
				t.Errorf("open diff\n Recv: %#v, open %#v\n Want %#v", got, view.diffOpen, tt.path)
			}
			tt.leave()
			waitBrowser(t, fixture.callbacks, func() bool {
				return !view.diffOpen && view.selectedCommit == tt.wantHash && len(tapSurfaces(view.detail)) > 0
			})
			if view.pane.Objects[0] != view.commitPane {
				t.Errorf("pane after leaving the diff\n Recv: %#v\n Want %#v", view.pane.Objects[0], view.commitPane)
			}
		})
	}
}

func TestGitRemoteGroups(t *testing.T) {
	ref := func(name string) worktrees.Ref { return worktrees.Ref{Name: name, Full: "refs/remotes/" + name} }
	tests := []struct {
		name    string
		remotes []string
		refs    []worktrees.Ref
		want    []gitRemoteGroup
	}{
		{name: "no remotes"},
		{name: "fetched and unfetched remotes", remotes: []string{"backup", "origin"}, refs: []worktrees.Ref{ref("origin/dev"), ref("origin/main")}, want: []gitRemoteGroup{
			{name: "backup"}, {name: "origin", refs: []worktrees.Ref{ref("origin/dev"), ref("origin/main")}},
		}},
		{name: "remote name nested under an unfetched remote", remotes: []string{"team", "team/upstream"}, refs: []worktrees.Ref{ref("team/upstream/main")}, want: []gitRemoteGroup{
			{name: "team"}, {name: "team/upstream", refs: []worktrees.Ref{ref("team/upstream/main")}},
		}},
		{name: "nested remotes both fetched", remotes: []string{"team/upstream", "team"}, refs: []worktrees.Ref{ref("team/main"), ref("team/upstream/main")}, want: []gitRemoteGroup{
			{name: "team/upstream", refs: []worktrees.Ref{ref("team/upstream/main")}}, {name: "team", refs: []worktrees.Ref{ref("team/main")}},
		}},
		{name: "branches of a removed remote", remotes: []string{"origin"}, refs: []worktrees.Ref{ref("gone/main"), ref("gone/dev")}, want: []gitRemoteGroup{
			{name: "origin"}, {name: "gone", refs: []worktrees.Ref{ref("gone/main"), ref("gone/dev")}},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := gitRemoteGroups(worktrees.Repository{RemoteNames: tt.remotes, Remotes: tt.refs})
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("gitRemoteGroups(%v, %v)\n Recv: %#v\n Want %#v", tt.remotes, tt.refs, got, tt.want)
			}
		})
	}
}

func TestGitViewListsANestedRemoteBranchOnce(t *testing.T) {
	fixture := startEditorBrowser(t, func(next http.Handler) http.Handler { return next })
	view := fixture.browser.gitView
	view.show(worktrees.Repository{
		RemoteNames: []string{"team", "team/upstream"},
		Remotes:     []worktrees.Ref{{Name: "team/upstream/main", Full: "refs/remotes/team/upstream/main", Commit: "aa"}},
	}, "", nil)
	texts := gitTexts(view.refs)
	if rows := tapSurfaces(view.refs); len(rows) != 1 || !slices.Contains(texts, "REMOTE · team") || !slices.Contains(texts, "REMOTE · team/upstream") ||
		!slices.Contains(texts, "main") || !slices.Contains(texts, "No fetched branches") {
		t.Errorf("nested remote sidebar\n Recv: %#v rows, %#v\n Want %#v", len(rows), texts, "one main row under team/upstream and an empty team")
	}
}

func TestGitViewGivesEveryLaneItsOwnPosition(t *testing.T) {
	fixture := startEditorBrowser(t, func(next http.Handler) http.Handler { return next })
	view := fixture.browser.gitView
	const parents = 13
	merge := worktrees.Commit{Hash: "merge"}
	commits := []worktrees.Commit{merge}
	for i := range parents {
		hash := "p" + strconv.Itoa(i)
		commits[0].Parents = append(commits[0].Parents, hash)
		commits = append(commits, worktrees.Commit{Hash: hash})
	}
	narrow := view.list.MinSize().Width
	view.show(worktrees.Repository{}, "", commits)
	row := view.newRow().(*fyne.Container)
	view.updateRow(0, row)
	ends := map[float32]bool{}
	for _, object := range row.Objects[0].(*fyne.Container).Objects {
		if line, ok := object.(*canvas.Line); ok {
			ends[line.Position2.X] = true
		}
	}
	if len(ends) != parents {
		t.Errorf("parent lane positions\n Recv: %#v\n Want %#v", len(ends), parents)
	}
	if wide := view.list.MinSize().Width; view.graphWidth < parents*gitLaneWidth || wide < narrow+(parents-1)*gitLaneWidth {
		t.Errorf("scrollable history width\n Recv: graph %#v, list %#v\n Want list at least %#v", view.graphWidth, wide, narrow+(parents-1)*gitLaneWidth)
	}
}
