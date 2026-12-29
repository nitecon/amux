package hud

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	fynetest "fyne.io/fyne/v2/test"
)

func TestWorkspaceFilesSkipNamedPipe(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a filesystem FIFO")
	}
	mkfifo, err := exec.LookPath("mkfifo")
	if err != nil {
		t.Skip("mkfifo is unavailable")
	}
	directory := t.TempDir()
	if output, err := exec.Command(mkfifo, filepath.Join(directory, "pipe")).CombinedOutput(); err != nil {
		t.Fatalf("create fixture pipe: %v: %s", err, output)
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	entries, _, err := listWorkspaceDirectory(root, ".")
	if err != nil || len(entries) != 0 {
		t.Fatalf("listed a special file: %v, %v", entries, err)
	}
	if _, err := readWorkspacePreview(root, "pipe"); err == nil {
		t.Fatal("preview accepted a named pipe")
	}
}

func TestWorkspacePreviewIsRootedAndLimited(t *testing.T) {
	parent := t.TempDir()
	rootPath := filepath.Join(parent, "checkout")
	if err := os.Mkdir(rootPath, 0755); err != nil {
		t.Fatal(err)
	}
	inside := strings.Repeat("a", maxWorkspacePreviewBytes+17)
	if err := os.WriteFile(filepath.Join(rootPath, "notes.md"), []byte(inside), 0600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(parent, "outside.txt")
	if err := os.WriteFile(outside, []byte("outside"), 0600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	preview, err := readWorkspacePreview(root, "notes.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(preview, inside[:maxWorkspacePreviewBytes]) || !strings.HasSuffix(preview, "\n[Preview limited to 64 KiB]") {
		t.Fatalf("preview was not byte bounded or marked: length=%d", len(preview))
	}
	if _, err := readWorkspacePreview(root, "../outside.txt"); err == nil {
		t.Fatal("preview escaped the attached checkout root")
	}
	if err := os.Symlink(outside, filepath.Join(rootPath, "outside-link.txt")); err != nil {
		t.Skipf("cannot create symlink fixture: %v", err)
	}
	if _, err := readWorkspacePreview(root, "outside-link.txt"); err == nil {
		t.Fatal("preview followed a symlink outside the attached checkout")
	}
}

func TestWorkspaceFileListingStaysInsideAttachedRoot(t *testing.T) {
	parent := t.TempDir()
	rootPath := filepath.Join(parent, "checkout")
	if err := os.Mkdir(rootPath, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(rootPath, "inside"), 0755); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	entries, truncated, err := listWorkspaceDirectory(root, ".")
	if err != nil || truncated {
		t.Fatalf("list root = %v, %v, %v", entries, truncated, err)
	}
	if len(entries) != 1 || entries[0].relative != "inside" || !entries[0].directory {
		t.Fatalf("root listing = %+v", entries)
	}
	if _, _, err := listWorkspaceDirectory(root, "../outside"); err == nil {
		t.Fatal("directory navigation escaped the attached checkout root")
	}
}

func TestWorkspaceFilesBindClearsPriorWorkspaceSelectionAndPreview(t *testing.T) {
	first := t.TempDir()
	second := t.TempDir()
	if err := os.WriteFile(filepath.Join(first, "first.md"), []byte("first workspace content"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(second, "second.md"), []byte("second workspace content"), 0600); err != nil {
		t.Fatal(err)
	}
	callbacks := newUICallbacks()
	pane := newWorkspaceFilesPane(callbacks.dispatch)
	t.Cleanup(pane.Close)
	pane.Bind("workspace-one", first)
	if pane.workspace != "workspace-one" || pane.rootPath == "" {
		t.Fatalf("first workspace did not bind: id=%q root=%q", pane.workspace, pane.rootPath)
	}
	pane.openPreview(workspaceFileEntry{name: "first.md", relative: "first.md"})
	waitBrowser(t, callbacks, func() bool {
		return strings.Contains(pane.preview.Text, "first workspace content")
	})

	pane.Bind("workspace-two", second)
	if pane.workspace != "workspace-two" || pane.selected != "" || pane.preview.Text != "" {
		t.Fatalf("workspace switch retained prior file state: id=%q selected=%q preview=%q", pane.workspace, pane.selected, pane.preview.Text)
	}
	waitBrowser(t, callbacks, func() bool {
		return len(pane.entries) == 1 && pane.entries[0].name == "second.md"
	})
	pane.openPreview(workspaceFileEntry{name: "first.md", relative: "first.md"})
	if strings.Contains(pane.preview.Text, "first workspace content") {
		t.Fatal("a stale selection exposed the previous workspace file")
	}
}

func TestWorkspaceFilesCancelAndDiscardResultsAfterWorkspaceSwitch(t *testing.T) {
	first, second, third := t.TempDir(), t.TempDir(), t.TempDir()
	for dir, name := range map[string]string{first: "first.md", second: "second.md", third: "third.md"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	firstRoot, _ := canonicalWorkspaceRoot(first)
	secondRoot, _ := canonicalWorkspaceRoot(second)
	thirdRoot, _ := canonicalWorkspaceRoot(third)
	callbacks := newUICallbacks()
	var applied atomic.Int32
	pane := newWorkspaceFilesPane(func(fn func()) {
		callbacks.dispatch(func() { fn(); applied.Add(1) })
	})
	t.Cleanup(pane.Close)

	firstListingStarted := make(chan struct{})
	firstListingCanceled := make(chan struct{})
	readDirectory := pane.readDirectory
	pane.readDirectory = func(ctx context.Context, root, relative string) ([]workspaceFileEntry, bool, error) {
		if root == firstRoot {
			close(firstListingStarted)
			<-ctx.Done()
			close(firstListingCanceled)
			return []workspaceFileEntry{{name: "first.md", relative: "first.md"}}, false, nil
		}
		return readDirectory(ctx, root, relative)
	}
	pane.Bind("first", first)
	select {
	case <-firstListingStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("first workspace listing did not start")
	}
	pane.Bind("second", second)
	waitBrowser(t, callbacks, func() bool {
		return pane.workspace == "second" && pane.rootPath == secondRoot && len(pane.entries) == 1 && pane.entries[0].name == "second.md"
	})
	select {
	case <-firstListingCanceled:
	case <-time.After(5 * time.Second):
		t.Fatal("workspace switch did not cancel the first listing")
	}
	waitApplied(t, callbacks, &applied, 2)
	if len(pane.entries) != 1 || pane.entries[0].name != "second.md" {
		t.Fatalf("stale first listing replaced the second workspace: %+v", pane.entries)
	}

	previewStarted := make(chan struct{})
	previewCanceled := make(chan struct{})
	readPreview := pane.readPreview
	pane.readPreview = func(ctx context.Context, root, relative string) (string, error) {
		if root == secondRoot {
			close(previewStarted)
			<-ctx.Done()
			close(previewCanceled)
			return "stale second workspace preview", nil
		}
		return readPreview(ctx, root, relative)
	}
	pane.openPreview(workspaceFileEntry{name: "second.md", relative: "second.md"})
	select {
	case <-previewStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("second workspace preview did not start")
	}
	pane.Bind("third", third)
	waitBrowser(t, callbacks, func() bool {
		return pane.workspace == "third" && pane.rootPath == thirdRoot && len(pane.entries) == 1 && pane.entries[0].name == "third.md"
	})
	select {
	case <-previewCanceled:
	case <-time.After(5 * time.Second):
		t.Fatal("workspace switch did not cancel the previous preview")
	}
	waitApplied(t, callbacks, &applied, 4)
	if pane.selected != "" || pane.preview.Text != "" {
		t.Fatalf("stale preview crossed workspace switch: selected=%q preview=%q", pane.selected, pane.preview.Text)
	}
}

func TestWorkspaceFilesDiscardStalePreviewWithinSameWorkspace(t *testing.T) {
	callbacks := newUICallbacks()
	var applied atomic.Int32
	pane := newWorkspaceFilesPane(func(fn func()) {
		callbacks.dispatch(func() { fn(); applied.Add(1) })
	})
	t.Cleanup(pane.Close)
	stale := make(chan struct{}, 1)
	defer close(stale)
	pane.readPreview = func(_ context.Context, _, relative string) (string, error) {
		if relative == "old.txt" {
			<-stale
			return "", errors.New("old preview failed")
		}
		return "latest preview", nil
	}
	pane.Bind("workspace", t.TempDir())
	waitApplied(t, callbacks, &applied, 1)
	pane.openPreview(workspaceFileEntry{relative: "old.txt"})
	pane.openPreview(workspaceFileEntry{relative: "new.txt"})
	waitBrowser(t, callbacks, func() bool { return pane.preview.Text == "latest preview" })
	stale <- struct{}{}
	waitApplied(t, callbacks, &applied, 3)
	if pane.selected != "new.txt" || pane.preview.Text != "latest preview" {
		t.Fatalf("stale error replaced latest preview: selected=%q preview=%q", pane.selected, pane.preview.Text)
	}
}

func TestWorkspaceFilesFoldersOpenInline(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "docs", "nested"), 0755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"docs/nested/notes.md", "readme.md"} {
		if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(name)), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	callbacks := newUICallbacks()
	pane := newWorkspaceFilesPane(callbacks.dispatch)
	t.Cleanup(pane.Close)
	pane.Bind("workspace", root)
	waitBrowser(t, callbacks, func() bool { return len(pane.visible) == 2 })

	tests := []struct {
		name string
		act  func()
		want []workspaceFileRow
	}{
		{
			name: "open directory beside sibling",
			act:  func() { pane.list.Select(0) },
			want: []workspaceFileRow{
				{workspaceFileEntry: workspaceFileEntry{name: "docs", relative: "docs", directory: true}},
				{workspaceFileEntry: workspaceFileEntry{name: "nested", relative: "docs/nested", directory: true}, depth: 1},
				{workspaceFileEntry: workspaceFileEntry{name: "readme.md", relative: "readme.md"}},
			},
		},
		{
			name: "click same directory to close",
			act:  func() { pane.list.Select(0) },
			want: []workspaceFileRow{
				{workspaceFileEntry: workspaceFileEntry{name: "docs", relative: "docs", directory: true}},
				{workspaceFileEntry: workspaceFileEntry{name: "readme.md", relative: "readme.md"}},
			},
		},
		{
			name: "expand all includes nested files",
			act:  pane.expand.OnTapped,
			want: []workspaceFileRow{
				{workspaceFileEntry: workspaceFileEntry{name: "docs", relative: "docs", directory: true}},
				{workspaceFileEntry: workspaceFileEntry{name: "nested", relative: "docs/nested", directory: true}, depth: 1},
				{workspaceFileEntry: workspaceFileEntry{name: "notes.md", relative: "docs/nested/notes.md"}, depth: 2},
				{workspaceFileEntry: workspaceFileEntry{name: "readme.md", relative: "readme.md"}},
			},
		},
		{
			name: "collapse all leaves checkout root",
			act:  pane.collapse.OnTapped,
			want: []workspaceFileRow{
				{workspaceFileEntry: workspaceFileEntry{name: "docs", relative: "docs", directory: true}},
				{workspaceFileEntry: workspaceFileEntry{name: "readme.md", relative: "readme.md"}},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.act()
			if !callbacks.wait(5*time.Second, func() bool { return slices.Equal(pane.visible, tt.want) }) {
				t.Fatalf("visible rows\n Recv: %#v\n Want: %#v", pane.visible, tt.want)
			}
		})
	}

	pane.list.Select(1)
	waitBrowser(t, callbacks, func() bool { return pane.preview.Text == "readme.md" })
}

func TestWorkspaceFilesExpandAllRespectsHidden(t *testing.T) {
	for _, tt := range []struct {
		name       string
		showHidden bool
	}{
		{name: "hidden folders excluded"},
		{name: "hidden folders included", showHidden: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			for _, name := range []string{".cache", ".git", "src"} {
				if err := os.Mkdir(filepath.Join(root, name), 0755); err != nil {
					t.Fatal(err)
				}
			}
			callbacks := newUICallbacks()
			pane := newWorkspaceFilesPane(callbacks.dispatch)
			t.Cleanup(pane.Close)
			pane.showHidden = tt.showHidden
			pane.Bind("workspace", root)
			waitBrowser(t, callbacks, func() bool { return len(pane.entries) == 3 })
			pane.expand.OnTapped()
			waitBrowser(t, callbacks, func() bool { return pane.expandAllCancel == nil })

			got := []bool{pane.branches["src"] != nil, pane.branches[".cache"] != nil, pane.branches[".git"] != nil}
			want := []bool{true, tt.showHidden, false}
			if !slices.Equal(got, want) {
				t.Errorf("expanded src, .cache, .git\n Recv: %v\n Want: %v", got, want)
			}
		})
	}
}

func TestWorkspaceFilesCollapseFolderCancelsLoading(t *testing.T) {
	for _, tt := range []struct {
		name string
		bulk bool
	}{
		{name: "individual folder load"},
		{name: "expand all", bulk: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			testWorkspaceFilesCancelFolderLoad(t, tt.bulk)
		})
	}
}

func testWorkspaceFilesCancelFolderLoad(t *testing.T, bulk bool) {
	t.Helper()
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "src"), 0755); err != nil {
		t.Fatal(err)
	}
	callbacks := newUICallbacks()
	var applied atomic.Int32
	pane := newWorkspaceFilesPane(func(fn func()) {
		callbacks.dispatch(func() { fn(); applied.Add(1) })
	})
	t.Cleanup(pane.Close)
	pane.Bind("workspace", root)
	waitApplied(t, callbacks, &applied, 1)
	wantApplied := int32(2)
	if bulk {
		pane.list.Select(0)
		waitApplied(t, callbacks, &applied, 2)
		wantApplied++
	}

	pane.readDirectory = func(ctx context.Context, _, _ string) ([]workspaceFileEntry, bool, error) {
		<-ctx.Done()
		return nil, false, ctx.Err()
	}
	if bulk {
		pane.expand.OnTapped()
	} else {
		pane.list.Select(0)
	}
	pane.list.Select(0)
	waitApplied(t, callbacks, &applied, wantApplied)

	if pane.status.Text != "" || pane.branches["src"] != nil {
		t.Errorf("collapsed folder and cleared progress\n Recv: status %q, branch %#v\n Want: empty status, nil branch",
			pane.status.Text, pane.branches["src"])
	}
}

func waitApplied(t *testing.T, callbacks *uiCallbacks, applied *atomic.Int32, want int32) {
	t.Helper()
	if !callbacks.wait(5*time.Second, func() bool { return applied.Load() >= want }) {
		t.Fatalf("processed callbacks=%d, want at least %d", applied.Load(), want)
	}
}

func captureFilesView(t *testing.T, name string, canvas fyne.Canvas) {
	t.Helper()
	directory := os.Getenv("AMUX_FILES_SNAPSHOT_DIR")
	if directory == "" {
		return
	}
	if err := os.MkdirAll(directory, 0700); err != nil {
		t.Fatal(err)
	}
	if err := writeHUDPNG(canvas, filepath.Join(directory, name+".png")); err != nil {
		t.Fatal(err)
	}
}

func TestContractingTabWidths(t *testing.T) {
	tests := []struct {
		name      string
		preferred []float32
		available float32
		gap       float32
		minW      float32
		maxW      float32
		want      []float32
	}{
		{
			name:      "empty tabs",
			available: 600, gap: 6, minW: 68, maxW: 220,
			want: nil,
		},
		{
			name:      "fits within available width and clamps min and max",
			preferred: []float32{40, 150, 300},
			available: 800, gap: 6, minW: 68, maxW: 220,
			want: []float32{68, 150, 220},
		},
		{
			name:      "wide tabs contract while short tab keeps preferred width",
			preferred: []float32{90, 200, 220, 180, 210},
			available: 600, gap: 6, minW: 68, maxW: 220,
			want: []float32{90, 121.5, 121.5, 121.5, 121.5},
		},
		{
			name:      "many tabs contract evenly above floor",
			preferred: []float32{160, 170, 180, 190, 200, 210},
			available: 600, gap: 6, minW: 68, maxW: 220,
			want: []float32{95, 95, 95, 95, 95, 95},
		},
		{
			name:      "overflowing tabs floor at min width",
			preferred: []float32{150, 150, 150, 150, 150, 150, 150, 150, 150, 150},
			available: 600, gap: 6, minW: 68, maxW: 220,
			want: []float32{68, 68, 68, 68, 68, 68, 68, 68, 68, 68},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := contractingTabWidths(tt.preferred, tt.available, tt.gap, tt.minW, tt.maxW)
			if len(got) != len(tt.want) {
				t.Fatalf("contractingTabWidths(%v)\n Recv: %#v\n Want %#v", tt.preferred, got, tt.want)
			}
			for i := range got {
				if math.Abs(float64(got[i]-tt.want[i])) > 0.01 {
					t.Errorf("contractingTabWidths(%v)[%d]\n Recv: %#v\n Want %#v", tt.preferred, i, got, tt.want)
					break
				}
			}
		})
	}
}

func TestFileTabLabels(t *testing.T) {
	tab := func(name, relative string) *workspaceFileTab {
		return &workspaceFileTab{entry: workspaceFileEntry{name: name, relative: relative}}
	}
	tests := []struct {
		name string
		tabs []*workspaceFileTab
		want []string
	}{
		{
			name: "unique basenames",
			tabs: []*workspaceFileTab{tab("README.md", "README.md"), tab("browser.go", "desktop/hud/browser.go")},
			want: []string{"README.md", "browser.go"},
		},
		{
			name: "duplicate basenames add parent folder",
			tabs: []*workspaceFileTab{tab("main.go", "cmd/main.go"), tab("main.go", "cmd/amux-release/main.go")},
			want: []string{"cmd/main.go", "amux-release/main.go"},
		},
		{
			name: "duplicate parent and basename fall back to full path",
			tabs: []*workspaceFileTab{tab("main.go", "a/sub/main.go"), tab("main.go", "b/sub/main.go")},
			want: []string{"a/sub/main.go", "b/sub/main.go"},
		},
		{
			name: "empty entry name derives basename",
			tabs: []*workspaceFileTab{tab("", "docs/Operations.md")},
			want: []string{"Operations.md"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := fileTabLabels(tt.tabs); !slices.Equal(got, tt.want) {
				t.Errorf("fileTabLabels()\n Recv: %#v\n Want %#v", got, tt.want)
			}
		})
	}
}

func TestFitTabLabel(t *testing.T) {
	tests := []struct {
		name  string
		text  string
		avail float32
		check func(t *testing.T, got string)
	}{
		{
			name:  "zero width returns empty",
			text:  "workspace_files.go",
			avail: 0,
			check: func(t *testing.T, got string) {
				if got != "" {
					t.Errorf("fitTabLabel()\n Recv: %#v\n Want %#v", got, "")
				}
			},
		},
		{
			name:  "ample width keeps full label",
			text:  "README.md",
			avail: 200,
			check: func(t *testing.T, got string) {
				if got != "README.md" {
					t.Errorf("fitTabLabel()\n Recv: %#v\n Want %#v", got, "README.md")
				}
			},
		},
		{
			name:  "narrow width truncates with ellipsis within budget",
			text:  "conversation_agents_test.go",
			avail: 72,
			check: func(t *testing.T, got string) {
				if !strings.HasSuffix(got, "…") || len(got) >= len("conversation_agents_test.go") {
					t.Errorf("fitTabLabel()\n Recv: %#v\n Want truncated label ending in ellipsis", got)
				}
				if w := measureTabText(got, 12, fyne.TextStyle{}).Width; w > 72 {
					t.Errorf("fitTabLabel() width\n Recv: %v\n Want <= 72", w)
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.check(t, fitTabLabel(tt.text, tt.avail, 12, fyne.TextStyle{}))
		})
	}
}

func TestWorkspaceFilesLayoutTabsAndEmptyState(t *testing.T) {
	app := fynetest.NewApp()
	app.Settings().SetTheme(WorkspaceTheme())
	t.Cleanup(app.Quit)

	root := t.TempDir()
	files := []string{
		"README.md",
		"workspace_files.go",
		"conversation_agents.go",
		"conversation_roster.go",
		"conversation_view.go",
		"navigation_model.go",
		"project_checkout.go",
		"task_workflow.go",
		"worktree_status.go",
		"settings_view.go",
	}
	if err := os.MkdirAll(filepath.Join(root, "docs"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "docs", "notes.md"), []byte("# Notes\nNested file content.\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range files {
		body := fmt.Sprintf("// %s\npackage hud\n\nfunc Example() string {\n\treturn %q\n}\n", name, name)
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}

	callbacks := newUICallbacks()
	pane := newWorkspaceFilesPane(callbacks.dispatch)
	t.Cleanup(pane.Close)
	window := fynetest.NewWindow(pane.Content())
	defer window.Close()
	window.Resize(fyne.NewSize(1200, 760))

	pane.Bind("workspace", root)
	waitBrowser(t, callbacks, func() bool { return len(pane.visible) == len(files)+1 })

	// No file should auto-open; the main panel shows the prompt pointing to the right-hand tree.
	if len(pane.tabs) != 0 || pane.selected != "" {
		t.Fatalf("Bind auto-opened a file\n Recv: tabs=%d selected=%q\n Want 0 tabs and empty selection", len(pane.tabs), pane.selected)
	}
	if pane.viewerHost.Objects[0] != pane.emptyView || pane.emptyMessage.Text != workspaceFilesEmptyHint {
		t.Fatalf("empty state\n Recv: view=%T message=%q\n Want emptyView with %q", pane.viewerHost.Objects[0], pane.emptyMessage.Text, workspaceFilesEmptyHint)
	}

	// Tree sits on the right side of the viewer, mirroring Chat's Network Agents panel.
	driver := app.Driver()
	viewerX := driver.AbsolutePositionForObject(pane.viewerHost).X
	treeX := driver.AbsolutePositionForObject(pane.treePane).X
	if treeX <= viewerX {
		t.Fatalf("tree position\n Recv: treeX=%v viewerX=%v\n Want tree to the right of viewer", treeX, viewerX)
	}
	captureFilesView(t, "files-empty", window.Canvas())

	// Open two files and verify tabs + duplicate guard + tab switching.
	pane.openPreview(workspaceFileEntry{name: files[0], relative: files[0]})
	pane.openPreview(workspaceFileEntry{name: files[1], relative: files[1]})
	waitBrowser(t, callbacks, func() bool { return strings.Contains(pane.preview.Text, files[1]) })
	if len(pane.tabs) != 2 || pane.viewerHost.Objects[0] != pane.fileView {
		t.Fatalf("two open files\n Recv: tabs=%d view=%T\n Want 2 tabs and fileView", len(pane.tabs), pane.viewerHost.Objects[0])
	}
	// Opening an already-open file switches to its tab without creating a duplicate.
	pane.openPreview(workspaceFileEntry{name: files[0], relative: files[0]})
	// The first file may still be loading: only the second one was awaited above.
	waitBrowser(t, callbacks, func() bool { return strings.Contains(pane.preview.Text, files[0]) })
	if len(pane.tabs) != 2 || pane.selected != files[0] || !strings.Contains(pane.preview.Text, files[0]) {
		t.Fatalf("reopening existing tab\n Recv: tabs=%d selected=%q preview=%q\n Want 2 tabs, selected=%q", len(pane.tabs), pane.selected, pane.preview.Text, files[0])
	}
	window.Resize(fyne.NewSize(1200, 760))
	twoTabWidth := pane.tabBar.Objects[1].Size().Width
	captureFilesView(t, "files-open", window.Canvas())

	// Open remaining files so there are 10 tabs; tabs must contract to fit.
	for _, name := range files[2:] {
		pane.openPreview(workspaceFileEntry{name: name, relative: name})
	}
	waitBrowser(t, callbacks, func() bool { return strings.Contains(pane.preview.Text, files[len(files)-1]) })
	window.Resize(fyne.NewSize(1200, 760))
	tenTabWidth := pane.tabBar.Objects[1].Size().Width
	if tenTabWidth >= twoTabWidth {
		t.Errorf("tabs did not contract as more files opened\n Recv: twoTabWidth=%v tenTabWidth=%v\n Want tenTabWidth < twoTabWidth", twoTabWidth, tenTabWidth)
	}
	captureFilesView(t, "files-contracted", window.Canvas())

	// Tap a tab to switch, then tap its close button to close it.
	secondTab := pane.tabBar.Objects[1].(*fileTabWidget)
	fynetest.Tap(secondTab)
	if pane.selected != files[1] {
		t.Fatalf("tapping tab\n Recv: %q\n Want %q", pane.selected, files[1])
	}
	activeTab := pane.tabBar.Objects[1].(*fileTabWidget)
	fynetest.Tap(activeTab.closeBtn)
	if len(pane.tabs) != len(files)-1 || pane.selected != files[0] {
		t.Fatalf("closing active tab\n Recv: tabs=%d selected=%q\n Want %d tabs, selected=%q", len(pane.tabs), pane.selected, len(files)-1, files[0])
	}

	// Close all remaining tabs and verify return to the empty state.
	for len(pane.tabs) > 0 {
		pane.closeTab(pane.tabs[0].entry.relative)
	}
	if pane.selected != "" || pane.preview.Text != "" || pane.viewerHost.Objects[0] != pane.emptyView {
		t.Fatalf("after closing last tab\n Recv: selected=%q preview=%q view=%T\n Want emptyView", pane.selected, pane.preview.Text, pane.viewerHost.Objects[0])
	}

	// Toggle the right-hand tree panel via the toolbar button and verify the
	// center expands and shrinks immediately at a fixed window size.
	shownWidth := pane.viewerHost.Size().Width
	fynetest.Tap(pane.treeToggle)
	if pane.treePane.Visible() {
		t.Errorf("tree toggle hide\n Recv: visible=true\n Want false")
	}
	hiddenWidth := pane.viewerHost.Size().Width
	if hiddenWidth <= shownWidth {
		t.Errorf("center width after hiding tree at fixed window size\n Recv: %#v\n Want > %#v", hiddenWidth, shownWidth)
	}
	fynetest.Tap(pane.treeToggle)
	if !pane.treePane.Visible() {
		t.Errorf("tree toggle show\n Recv: visible=false\n Want true")
	}
	restoredWidth := pane.viewerHost.Size().Width
	if restoredWidth != shownWidth {
		t.Errorf("center width after showing tree at fixed window size\n Recv: %#v\n Want %#v", restoredWidth, shownWidth)
	}
}

func TestWorkspaceFilesCloseTabCancelsInFlightPreview(t *testing.T) {
	callbacks := newUICallbacks()
	var applied atomic.Int32
	pane := newWorkspaceFilesPane(func(fn func()) {
		callbacks.dispatch(func() { fn(); applied.Add(1) })
	})
	t.Cleanup(pane.Close)

	started := make(chan struct{})
	canceled := make(chan struct{})
	pane.readPreview = func(ctx context.Context, _, _ string) (string, error) {
		close(started)
		<-ctx.Done()
		close(canceled)
		return "late content", nil
	}
	pane.Bind("workspace", t.TempDir())
	waitApplied(t, callbacks, &applied, 1)

	pane.openPreview(workspaceFileEntry{name: "slow.txt", relative: "slow.txt"})
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("preview read did not start")
	}
	pane.closeTab("slow.txt")
	select {
	case <-canceled:
	case <-time.After(5 * time.Second):
		t.Fatal("closing tab did not cancel in-flight preview read")
	}
	waitApplied(t, callbacks, &applied, 2)
	if pane.selected != "" || pane.preview.Text != "" || len(pane.tabs) != 0 {
		t.Errorf("late preview mutated closed tab state\n Recv: selected=%q preview=%q tabs=%d\n Want empty", pane.selected, pane.preview.Text, len(pane.tabs))
	}
}

func TestWorkspaceFilesLongPathHeaderKeepsBoundedMinWidth(t *testing.T) {
	app := fynetest.NewApp()
	app.Settings().SetTheme(WorkspaceTheme())
	t.Cleanup(app.Quit)

	root := t.TempDir()
	shortRel := "a.go"
	longRel := "deeply/nested/workspace/package/directory/structure/with/a/very/long/path/component/very_long_source_filename_for_header_truncation_check.go"
	for _, rel := range []string{shortRel, longRel} {
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("package sample\n// "+rel+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}

	callbacks := newUICallbacks()
	pane := newWorkspaceFilesPane(callbacks.dispatch)
	t.Cleanup(pane.Close)
	window := fynetest.NewWindow(pane.Content())
	defer window.Close()
	window.Resize(fyne.NewSize(900, 600))

	pane.Bind("workspace", root)
	waitBrowser(t, callbacks, func() bool { return len(pane.visible) > 0 })

	pane.openPreview(workspaceFileEntry{name: "a.go", relative: shortRel})
	waitBrowser(t, callbacks, func() bool { return strings.Contains(pane.preview.Text, shortRel) })
	shortMinWidth := pane.Content().MinSize().Width

	tests := []struct {
		name     string
		relative string
		entry    string
	}{
		{
			name:     "long nested relative path does not expand min width",
			relative: longRel,
			entry:    "very_long_source_filename_for_header_truncation_check.go",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pane.openPreview(workspaceFileEntry{name: tt.entry, relative: tt.relative})
			waitBrowser(t, callbacks, func() bool { return strings.Contains(pane.preview.Text, tt.relative) })
			window.Resize(fyne.NewSize(900, 600))

			gotMinWidth := pane.Content().MinSize().Width
			if gotMinWidth > shortMinWidth {
				t.Errorf("pane.Content().MinSize().Width for %q\n Recv: %#v\n Want <= %#v", tt.relative, gotMinWidth, shortMinWidth)
			}
			driver := app.Driver()
			headerRight := driver.AbsolutePositionForObject(pane.fileHeaderIdentity).X + pane.fileHeaderIdentity.Size().Width
			treeLeft := driver.AbsolutePositionForObject(pane.treePane).X
			if headerRight > treeLeft {
				t.Errorf("fileHeaderIdentity right edge vs treePane left edge\n Recv: %#v > %#v\n Want <= %#v", headerRight, treeLeft, treeLeft)
			}
		})
	}
}

func TestWorkspaceFilesPreserveScrollOnInactiveCloseAndReselect(t *testing.T) {
	app := fynetest.NewApp()
	app.Settings().SetTheme(WorkspaceTheme())
	t.Cleanup(app.Quit)

	root := t.TempDir()
	longBody := strings.Repeat("line of workspace file content\n", 80)
	for _, name := range []string{"first.txt", "second.txt", "third.txt"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(name+"\n"+longBody), 0600); err != nil {
			t.Fatal(err)
		}
	}

	callbacks := newUICallbacks()
	pane := newWorkspaceFilesPane(callbacks.dispatch)
	t.Cleanup(pane.Close)
	window := fynetest.NewWindow(pane.Content())
	defer window.Close()
	window.Resize(fyne.NewSize(1000, 500))

	pane.Bind("workspace", root)
	waitBrowser(t, callbacks, func() bool { return len(pane.visible) == 3 })

	for _, name := range []string{"first.txt", "second.txt", "third.txt"} {
		pane.openPreview(workspaceFileEntry{name: name, relative: name})
	}
	waitBrowser(t, callbacks, func() bool { return strings.HasPrefix(pane.preview.Text, "third.txt\n") })

	wantOffset := fyne.NewPos(0, 120)
	pane.previewScroll.Offset = wantOffset

	tests := []struct {
		name string
		act  func()
	}{
		{
			name: "reselect active tab",
			act:  func() { pane.selectTab("third.txt") },
		},
		{
			name: "reopen active file from tree",
			act:  func() { pane.openPreview(workspaceFileEntry{name: "third.txt", relative: "third.txt"}) },
		},
		{
			name: "close inactive tab",
			act:  func() { pane.closeTab("first.txt") },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.act()
			if pane.selected != "third.txt" {
				t.Fatalf("selected tab\n Recv: %#v\n Want %#v", pane.selected, "third.txt")
			}
			if got := pane.previewScroll.Offset; got != wantOffset {
				t.Errorf("previewScroll.Offset\n Recv: %#v\n Want %#v", got, wantOffset)
			}
		})
	}
}

func TestWorkspaceFilesOverflowScrollsActiveTabIntoView(t *testing.T) {
	app := fynetest.NewApp()
	app.Settings().SetTheme(WorkspaceTheme())
	t.Cleanup(app.Quit)

	root := t.TempDir()
	const count = 16
	names := make([]string, count)
	for i := range count {
		names[i] = fmt.Sprintf("file_%02d.go", i)
		if err := os.WriteFile(filepath.Join(root, names[i]), []byte("package hud\n// "+names[i]+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}

	callbacks := newUICallbacks()
	pane := newWorkspaceFilesPane(callbacks.dispatch)
	t.Cleanup(pane.Close)
	window := fynetest.NewWindow(pane.Content())
	defer window.Close()
	window.Resize(fyne.NewSize(900, 600))

	pane.Bind("workspace", root)
	waitBrowser(t, callbacks, func() bool { return len(pane.visible) == count })

	// Open 15 files so the strip overflows at fileTabMinWidth.
	for _, name := range names[:count-1] {
		pane.openPreview(workspaceFileEntry{name: name, relative: name})
	}
	waitBrowser(t, callbacks, func() bool { return strings.Contains(pane.preview.Text, names[count-2]) })

	viewport := pane.tabScroll.Size().Width
	if pane.tabBar.Size().Width <= viewport {
		t.Fatalf("expected overflowing tab strip\n Recv: content=%v viewport=%v\n Want content > viewport", pane.tabBar.Size().Width, viewport)
	}

	assertActiveVisible := func(t *testing.T, wantRelative string) {
		t.Helper()
		idx := slices.IndexFunc(pane.tabs, func(tab *workspaceFileTab) bool { return tab.entry.relative == wantRelative })
		if idx < 0 {
			t.Fatalf("active tab %q not found", wantRelative)
		}
		active := pane.tabBar.Objects[idx]
		left := active.Position().X
		right := left + active.Size().Width
		offsetX := pane.tabScroll.Offset.X
		vp := pane.tabScroll.Size().Width
		if left < offsetX || right > offsetX+vp {
			t.Errorf("active tab %q [%v, %v] outside viewport [%v, %v]", wantRelative, left, right, offsetX, offsetX+vp)
		}
	}

	tests := []struct {
		name string
		act  func()
		want string
	}{
		{
			name: "opening new tab from scrolled-left strip reveals appended tab",
			act: func() {
				pane.tabScroll.Offset = fyne.Position{}
				pane.tabScroll.Refresh()
				pane.openPreview(workspaceFileEntry{name: names[count-1], relative: names[count-1]})
			},
			want: names[count-1],
		},
		{
			name: "selecting first offscreen tab scrolls strip left",
			act: func() {
				pane.selectTab(names[0])
			},
			want: names[0],
		},
		{
			name: "reopening offscreen last tab from tree scrolls strip right",
			act: func() {
				pane.openPreview(workspaceFileEntry{name: names[count-1], relative: names[count-1]})
			},
			want: names[count-1],
		},
		{
			name: "reselecting active tab after manual scroll reveals it",
			act: func() {
				pane.tabScroll.Offset = fyne.Position{}
				pane.tabScroll.Refresh()
				pane.selectTab(names[count-1])
			},
			want: names[count-1],
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.act()
			if pane.selected != tt.want {
				t.Fatalf("selected tab\n Recv: %#v\n Want %#v", pane.selected, tt.want)
			}
			assertActiveVisible(t, tt.want)
		})
	}
}
