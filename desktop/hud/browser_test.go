package hud

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	fynetest "fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/google/uuid"
	"github.com/nitecon/amux/auth"
	server "github.com/nitecon/amux/gateway"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/testfixture"
	"github.com/nitecon/amux/worker/conversation"
	"github.com/nitecon/amux/worker/identity/agent"
	"github.com/nitecon/amux/worktrees"
)

type browserHTTPFixture struct {
	mu            sync.Mutex
	statusQueries []string
	todoStarted   chan struct{}
	releaseTodo   chan struct{}
	blockStatus   string
	projects      []storage.ProjectOverview
	taskParent    *storage.TaskParent
	releaseParent chan struct{}
}

func (f *browserHTTPFixture) handler(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/v1/projects":
		writeBrowserJSON(w, f.projects)
	case strings.HasSuffix(r.URL.Path, "/tasks"):
		status := r.URL.Query().Get("status")
		f.mu.Lock()
		f.statusQueries = append(f.statusQueries, status)
		f.mu.Unlock()
		if status == f.blockStatus && f.todoStarted != nil {
			select {
			case f.todoStarted <- struct{}{}:
			default:
			}
			select {
			case <-f.releaseTodo:
			case <-r.Context().Done():
				return
			}
		}
		project := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/projects/"), "/tasks")
		title, id := "Done item", "done-id"
		if status == "todo" {
			title, id = "Todo item", "todo-id"
		}
		if project != "demo" {
			title, id = "Other project task", project+"-task"
		}
		writeBrowserJSON(w, []storage.TaskSummary{{ID: id, Title: title, Status: statusOrTodo(status), UpdatedAt: 1, Parent: f.taskParent}})
	case strings.HasSuffix(r.URL.Path, "/conversations"):
		writeBrowserJSON(w, []storage.Conversation{})
	case strings.Contains(r.URL.Path, "/tasks/"):
		id := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		if f.taskParent != nil && id == f.taskParent.ID && f.releaseParent != nil {
			select {
			case <-f.releaseParent:
			case <-r.Context().Done():
				return
			}
			writeBrowserJSON(w, map[string]any{"id": id, "project_ident": "demo", "title": "Completed parent", "status": "done"})
			return
		}
		writeBrowserJSON(w, map[string]any{"id": id, "project_ident": "demo", "title": "Browser task", "status": "todo", "specification": "Inspect this task", "comments": []storage.TaskComment{}})
	default:
		http.NotFound(w, r)
	}
}

func writeBrowserJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}

func statusOrTodo(status string) string {
	if status == "" {
		return "todo"
	}
	return status
}

func newBrowserTestClient(t *testing.T, fixture *browserHTTPFixture) *gatewayclient.Client {
	t.Helper()
	host := httptest.NewServer(http.HandlerFunc(fixture.handler))
	t.Cleanup(host.Close)
	client, err := gatewayclient.New(host.URL, "browser-test", host.Client())
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func waitBrowser(t *testing.T, q *uiCallbacks, condition func() bool) {
	t.Helper()
	if !q.wait(5*time.Second, condition) {
		t.Fatal("timed out waiting for browser update")
	}
}

func TestBrowserShowsTasksWhileParentDetailsLoad(t *testing.T) {
	app := fynetest.NewApp()
	t.Cleanup(app.Quit)
	fixture := &browserHTTPFixture{
		projects:      []storage.ProjectOverview{{Project: storage.Project{Ident: "demo"}}},
		taskParent:    &storage.TaskParent{ID: "parent-id", Title: "Parent summary"},
		releaseParent: make(chan struct{}),
	}
	client := newBrowserTestClient(t, fixture)
	callbacks := newUICallbacks()
	browser, err := NewBrowser(BrowserConfig{Client: client, Project: "demo", Dispatch: callbacks.dispatch})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { browser.Close(); browser.Wait(); callbacks.pump() })
	browser.Start(t.Context())

	waitBrowser(t, callbacks, func() bool { return len(browser.visibleTasks) == 2 })
	if !taskExists(browser.visibleTasks, "done-id") || !taskExists(browser.visibleTasks, "parent-id") || !activeTaskListLoading(browser) {
		t.Fatalf("rows while parent detail is blocked: %+v", browser.visibleTasks)
	}
	close(fixture.releaseParent)
	waitBrowser(t, callbacks, func() bool {
		if activeTaskListLoading(browser) {
			return false
		}
		for _, item := range browser.visibleTasks {
			if item.ID == "parent-id" && item.Title == "Completed parent" {
				return true
			}
		}
		return false
	})

	// A refresh keeps the loaded parent on screen; repainting with the unloaded
	// one would reorder the list on every refresh.
	browser.refreshTasks()
	if !activeTaskListLoading(browser) {
		t.Fatal("refresh did not start")
	}
	waitBrowser(t, callbacks, func() bool {
		for _, item := range browser.visibleTasks {
			if item.ID == "parent-id" && item.Title != "Completed parent" {
				t.Fatalf("refresh repainted the list with an unloaded parent: %+v", item)
			}
		}
		return !activeTaskListLoading(browser)
	})
}

func TestBrowserDelegationCaptions(t *testing.T) {
	project, linkedID := "other", "linked-task"
	tests := []struct {
		name        string
		from, to    *string
		queueReason string
		want        string
	}{
		{name: "incoming", from: &project, want: "Delegated from other"},
		{name: "incoming without runners", from: &project, want: "Delegated from other", queueReason: "No machine is running agents for this project"},
		{name: "outgoing waiting for target", to: &project, want: "Delegated to other", queueReason: "Waiting on other task 00000000-0000-4000-8000-000000000000 (in_progress)"},
		{name: "outgoing", to: &project, want: "Delegated to other"},
		{name: "ordinary"},
	}
	b := newLocalBrowser(t)
	for _, tt := range tests {
		for _, status := range []string{"todo", "in_progress", "user_review", "done"} {
			t.Run(tt.name+"/"+status, func(t *testing.T) {
				task := storage.Task{ID: "task", ProjectIdent: "demo", Title: "Work", Status: status, DelegatedFromProjectIdent: tt.from, DelegatedToProjectIdent: tt.to, DelegatedFromTaskID: &linkedID, DelegatedToTaskID: &linkedID}
				row := storage.TaskSummary{ID: task.ID, Title: task.Title, Status: status, DelegatedFromProjectIdent: tt.from, DelegatedToProjectIdent: tt.to, QueueReason: tt.queueReason}
				b.selectedProject, b.selectedTask = "demo", task.ID
				b.taskItems = []storage.TaskSummary{row}
				b.applyTaskFilter()
				item := b.tasks.CreateItem()
				templateHeight := item.MinSize().Height
				b.tasks.UpdateItem(0, item)
				card := item.(*fyne.Container).Objects[0]
				label := browserCardObject(card.(*fyne.Container), 2).(*widget.Label)
				if label.Text != tt.want || label.Visible() != (tt.want != "") {
					t.Errorf("list caption\n Recv: %#v visible=%t\n Want %#v", label.Text, label.Visible(), tt.want)
				}
				if tt.want == "" && item.MinSize().Height != templateHeight {
					t.Errorf("ordinary row height\n Recv: %v\n Want %v", item.MinSize().Height, templateHeight)
				}
				if tt.want != "" && item.MinSize().Height <= templateHeight {
					t.Errorf("delegated row did not add caption height: %v <= %v", item.MinSize().Height, templateHeight)
				}
				b.taskBoard.setItems([]storage.TaskSummary{row})
				for _, lane := range b.taskBoard.lanes {
					if len(lane.items) == 0 {
						continue
					}
					item := lane.list.CreateItem()
					lane.list.UpdateItem(0, item)
					caption := browserCardObject(item.(*taskBoardCard).content.(*fyne.Container), 1).(*widget.Label).Text
					if row.QueueReason != "" && !strings.HasPrefix(caption, browserStatusLabel(status)+" · "+tt.want+" · "+row.QueueReason) {
						t.Errorf("delegation must precede long queue reason: %q", caption)
					}
					if tt.want != "" && !strings.Contains(caption, tt.want) || tt.want == "" && strings.Contains(caption, "Delegated") {
						t.Errorf("board caption: %q, want %q", caption, tt.want)
					}
				}
				b.applyTaskDetail("demo", task.ID, b.taskGen, &storage.TaskDetail{Task: task}, nil, "", false, nil)
				if tt.want != "" && !strings.Contains(b.taskMeta.Text, tt.want) || tt.want == "" && strings.Contains(b.taskMeta.Text, "Delegated") {
					t.Errorf("detail caption: %q, want %q", b.taskMeta.Text, tt.want)
				}
			})
		}
	}
}

func TestBrowserShowsTaskSnapshotBeforeQueuedRefresh(t *testing.T) {
	fixture := startEditorBrowser(t, withoutComposerNavigationStream)
	browser := fixture.browser
	state := browser.currentTaskListState("demo")
	if state == nil {
		t.Fatal("missing demo task list state")
	}
	state.loading, state.refreshPending = true, true
	items := append([]storage.TaskSummary(nil), state.items...)
	items = append(items, storage.TaskSummary{ID: "new-task", Title: "New task", Status: "todo"})
	browser.applyWorkspaceTasks(browser.activeWorkspaceID, "demo", state.bindingGeneration, state.queryGeneration, state.status, state.allStates, items, nil, true)
	if !taskExists(browser.visibleTasks, "new-task") || !state.loading {
		t.Fatalf("snapshot should be visible while the queued refresh runs: %+v", browser.visibleTasks)
	}
}

func TestBrowserStatusGenerationSearchFavoriteAndPreview(t *testing.T) {
	app := fynetest.NewApp()
	t.Cleanup(app.Quit)
	fixture := &browserHTTPFixture{
		projects:    []storage.ProjectOverview{{Project: storage.Project{Ident: "alpha"}}, {Project: storage.Project{Ident: "demo"}}},
		todoStarted: make(chan struct{}, 1), releaseTodo: make(chan struct{}), blockStatus: "todo",
	}
	client := newBrowserTestClient(t, fixture)
	callbacks := newUICallbacks()
	browser, err := NewBrowser(BrowserConfig{Client: client, Project: "demo", Dispatch: callbacks.dispatch})
	if err != nil {
		t.Fatal(err)
	}
	window := fynetest.NewWindow(browser.Content())
	window.Resize(fyne.NewSize(1280, 760))
	t.Cleanup(func() { browser.Close(); browser.Wait(); callbacks.pump(); window.Close() })
	browser.Start(context.Background())
	waitBrowser(t, callbacks, func() bool { return browser.selectedProject == "demo" && len(browser.taskItems) == 1 })
	fixture.mu.Lock()
	initialStatus := fixture.statusQueries[0]
	fixture.mu.Unlock()
	if initialStatus != "todo,in_progress,stalled" {
		t.Fatalf("default active status sent %q", initialStatus)
	}
	callbacks.dispatch(func() { browser.statusSelect.SetSelected("Queued") })
	deadline := time.Now().Add(3 * time.Second)
	for {
		callbacks.pump()
		select {
		case <-fixture.todoStarted:
			goto todoStarted
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("todo status request did not reach gateway")
		}
		time.Sleep(5 * time.Millisecond)
	}
todoStarted:
	callbacks.dispatch(func() { browser.statusSelect.SetSelected("Done") })
	waitBrowser(t, callbacks, func() bool { return len(browser.taskItems) == 1 && browser.taskItems[0].Status == "done" })
	close(fixture.releaseTodo)
	// The older all-status response must not overwrite the newer done filter.
	time.Sleep(30 * time.Millisecond)
	callbacks.pump()
	if len(browser.taskItems) != 1 || browser.taskItems[0].Status != "done" {
		t.Fatal("stale all-status response replaced the selected status results")
	}
	callbacks.dispatch(func() { browser.projectSearch.SetText("alph") })
	callbacks.pump()
	if len(browser.visibleProjects) != 1 || browser.visibleProjects[0].Ident != "alpha" || browser.selectedProject != "demo" {
		t.Fatal("project filtering changed the selected project or returned the wrong row")
	}
	callbacks.dispatch(func() { browser.projects.Select(0) })
	waitBrowser(t, callbacks, func() bool { return browser.selectedProject == "alpha" })
	callbacks.dispatch(func() { fynetest.Tap(browser.selectedProjectFavorite) })
	callbacks.pump()
	if !browser.prefs.Favorites[FavoriteKey(client.Endpoint(), "alpha")] {
		t.Fatal("favorite button did not record the selected project")
	}
	file, err := os.Create(filepath.Join(t.TempDir(), "amux-browser-preview.png"))
	if err != nil {
		t.Fatal(err)
	}
	if err = png.Encode(file, window.Canvas().Capture()); err != nil {
		file.Close()
		t.Fatal(err)
	}
	if err = file.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestBrowserRestoresSelectionFromExplicitPreferences(t *testing.T) {
	app := fynetest.NewApp()
	t.Cleanup(app.Quit)
	fixture := &browserHTTPFixture{projects: []storage.ProjectOverview{{Project: storage.Project{Ident: "demo"}}}}
	client := newBrowserTestClient(t, fixture)
	path := filepath.Join(t.TempDir(), "browser.json")
	prefs := NavigationPreferences{Favorites: map[string]bool{}, Selections: map[string]NavigationSelection{client.Endpoint(): {Project: "demo", Task: "done-id", Status: "all"}}}
	if err := SaveNavigationPreferences(path, prefs); err != nil {
		t.Fatal(err)
	}
	callbacks := newUICallbacks()
	browser, err := NewBrowser(BrowserConfig{Client: client, PreferencesPath: path, Dispatch: callbacks.dispatch})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { browser.Close(); browser.Wait(); callbacks.pump() })
	browser.Start(context.Background())
	waitBrowser(t, callbacks, func() bool {
		return browser.selectedProject == "demo" && browser.selectedTask == "done-id" && browser.selectedTaskDetail != nil
	})
	if browser.selection.Status != "all" {
		t.Fatalf("restored status %q", browser.selection.Status)
	}
}

func TestBrowserStatusGroupsDefaultAndCompletedScope(t *testing.T) {
	app := fynetest.NewApp()
	t.Cleanup(app.Quit)
	fixture := &browserHTTPFixture{projects: []storage.ProjectOverview{{Project: storage.Project{Ident: "demo"}}}}
	client := newBrowserTestClient(t, fixture)
	callbacks := newUICallbacks()
	browser, err := NewBrowser(BrowserConfig{Client: client, Project: "demo", Dispatch: callbacks.dispatch})
	if err != nil {
		t.Fatal(err)
	}
	window := fynetest.NewWindow(browser.Content())
	t.Cleanup(func() { browser.Close(); browser.Wait(); callbacks.pump(); window.Close() })
	browser.Start(context.Background())
	waitBrowser(t, callbacks, func() bool { return browser.selectedProject == "demo" && len(browser.taskItems) == 1 })
	if browser.selection.Status != browserStatusActive || browser.statusSelect.Selected != "Active" {
		t.Fatalf("new workspace status = %q (%q), want Active", browser.selection.Status, browser.statusSelect.Selected)
	}
	fixture.mu.Lock()
	initial := fixture.statusQueries[0]
	fixture.mu.Unlock()
	if initial != "todo,in_progress,stalled" {
		t.Fatalf("Active scope = %q", initial)
	}

	callbacks.dispatch(func() { browser.statusSelect.SetSelected("Completed") })
	waitBrowser(t, callbacks, func() bool {
		fixture.mu.Lock()
		defer fixture.mu.Unlock()
		return browser.selection.Status == browserStatusCompleted && len(fixture.statusQueries) >= 2 && fixture.statusQueries[len(fixture.statusQueries)-1] == "done,cancelled"
	})
	fixture.mu.Lock()
	completed := fixture.statusQueries[len(fixture.statusQueries)-1]
	fixture.mu.Unlock()
	if completed != "done,cancelled" {
		t.Fatalf("Completed scope = %q", completed)
	}
}

// Hold the acknowledgement after the real API commits, rather than delaying
// before the operation. Detail refreshes may observe the new row in this gap.
type committedTaskResponse struct {
	method, path string
	entered      chan struct{}
	release      chan struct{}
	once         sync.Once
	calls        atomic.Int32
}

func newCommittedTaskResponse(t *testing.T, method, path string) *committedTaskResponse {
	t.Helper()
	g := &committedTaskResponse{method: method, path: path, entered: make(chan struct{}), release: make(chan struct{})}
	t.Cleanup(g.unblock)
	return g
}

func (g *committedTaskResponse) unblock() { g.once.Do(func() { close(g.release) }) }

func (g *committedTaskResponse) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != g.method || r.URL.Path != g.path {
			next.ServeHTTP(w, r)
			return
		}
		result := httptest.NewRecorder()
		next.ServeHTTP(result, r)
		if g.calls.Add(1) == 1 {
			close(g.entered)
			select {
			case <-g.release:
			case <-r.Context().Done():
				return
			}
		}
		for key, values := range result.Header() {
			w.Header()[key] = values
		}
		w.WriteHeader(result.Code)
		_, _ = w.Write(result.Body.Bytes())
	})
}

func (g *committedTaskResponse) await(t *testing.T) {
	t.Helper()
	select {
	case <-g.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("task request did not commit")
	}
}

func TestBrowserCommentComposerPreservesMetadataUntilSaveOrCancel(t *testing.T) {
	for _, save := range []bool{false, true} {
		name := "cancel"
		if save {
			name = "save"
		}
		t.Run(name, func(t *testing.T) {
			fixture := startEditorBrowser(t, func(h http.Handler) http.Handler { return h })
			c, e := fixture.browser.taskComposer, fixture.browser.taskEditor
			e.titleEntry.SetText("Unsaved title")
			e.descriptionEntry.SetText("Unsaved description")
			e.specificationEntry.SetText("Unsaved specification")
			c.commentEntry.SetText("A human comment\nwith preserved lines")
			fynetest.Tap(c.commentSubmit)
			waitBrowser(t, fixture.callbacks, func() bool {
				return !c.commentDraft("demo", fixture.first.ID).inFlight && c.commentStatus.Text == "Comment posted."
			})
			if c.commentEntry.Text != "" {
				t.Fatalf("acknowledged comment retained submitted text: %q", c.commentEntry.Text)
			}
			if e.titleEntry.Text != "Unsaved title" || e.descriptionEntry.Text != "Unsaved description" || e.specificationEntry.Text != "Unsaved specification" {
				t.Fatal("posting changed unsaved metadata")
			}
			stored, err := fixture.store.Task(context.Background(), "demo", fixture.first.ID)
			if err != nil || stored.Task.Title != "First" || len(stored.Comments) != 1 {
				t.Fatalf("comment also saved metadata or duplicated: %+v %v", stored, err)
			}
			if stored.Comments[0].AuthorType != "user" || stored.Comments[0].Origin != nil {
				t.Fatalf("wrong comment provenance: %+v", stored.Comments[0])
			}
			if save {
				fynetest.Tap(e.save)
				waitBrowser(t, fixture.callbacks, func() bool {
					return !e.drafts[taskEditorKey("demo", fixture.first.ID)].inFlight && e.status.Text == "Task saved"
				})
				stored, err = fixture.store.Task(context.Background(), "demo", fixture.first.ID)
				if err != nil || stored.Task.Title != "Unsaved title" || stored.Task.Description == nil || *stored.Task.Description != "Unsaved description" || stored.Task.Details == nil || *stored.Task.Details != "Unsaved specification" {
					t.Fatalf("explicit save failed: %+v %v", stored, err)
				}
			} else {
				fynetest.Tap(e.cancel)
				if e.titleEntry.Text != "First" || e.descriptionEntry.Text != "" || e.specificationEntry.Text != "Initial specification" {
					t.Fatal("explicit cancel failed to restore metadata")
				}
			}
		})
	}
}

func TestBrowserCommentReceiptCannotClearNewerDraftOrAnotherTask(t *testing.T) {
	gate := newCommittedTaskResponse(t, http.MethodPost, "")
	fixture := startEditorBrowser(t, gate.wrap)
	gate.path = "/v1/projects/demo/tasks/" + fixture.first.ID + "/comments"
	b, c := fixture.browser, fixture.browser.taskComposer
	c.commentEntry.SetText("First submitted comment")
	fynetest.Tap(c.commentSubmit)
	gate.await(t)
	if !c.commentSubmit.Disabled() || c.commentEntry.Disabled() {
		t.Fatal("pending comment must block duplicate submit while allowing typing")
	}
	c.commentEntry.SetText("Newer unsent comment")
	b.selectTask(fixture.second.ID)
	waitBrowser(t, fixture.callbacks, func() bool { return b.selectedTaskDetail != nil && b.selectedTaskDetail.Task.ID == fixture.second.ID })
	c.commentEntry.SetText("Second task draft")
	gate.unblock()
	waitBrowser(t, fixture.callbacks, func() bool { return !c.commentDraft("demo", fixture.first.ID).inFlight })
	if b.selectedTask != fixture.second.ID || c.commentEntry.Text != "Second task draft" {
		t.Fatal("late receipt changed the current task or draft")
	}
	b.selectTask(fixture.first.ID)
	waitBrowser(t, fixture.callbacks, func() bool { return b.selectedTaskDetail != nil && b.selectedTaskDetail.Task.ID == fixture.first.ID })
	if c.commentEntry.Text != "Newer unsent comment" || gate.calls.Load() != 1 {
		t.Fatalf("newer draft lost or POST replayed: %q calls=%d", c.commentEntry.Text, gate.calls.Load())
	}
	stored, err := fixture.store.Task(context.Background(), "demo", fixture.first.ID)
	if err != nil || len(stored.Comments) != 1 || stored.Comments[0].Content != "First submitted comment" {
		t.Fatalf("unexpected committed comment: %+v %v", stored, err)
	}
}

func TestBrowserUncertainCommentRequiresExplicitSuccessfulRefresh(t *testing.T) {
	var posts atomic.Int32
	var failDetail atomic.Bool
	fixture := startEditorBrowser(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/navigation/stream" {
				http.NotFound(w, r)
				return
			}
			if r.Method == http.MethodGet && failDetail.Load() && strings.HasPrefix(r.URL.Path, "/v1/projects/demo/tasks/") && !strings.HasSuffix(r.URL.Path, "/conversations") {
				http.Error(w, "fixture refresh failure", 503)
				return
			}
			if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/comments") {
				posts.Add(1)
				result := httptest.NewRecorder()
				next.ServeHTTP(result, r) // Commit before hiding the acknowledgement.
				http.Error(w, "fixture acknowledgement lost", 503)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	b, c := fixture.browser, fixture.browser.taskComposer
	b.taskEditor.titleEntry.SetText("Unsaved local title")
	c.commentEntry.SetText("Keep this uncertain comment draft")
	fynetest.Tap(c.commentSubmit)
	draft := c.commentDraft("demo", fixture.first.ID)
	waitBrowser(t, fixture.callbacks, func() bool { return !draft.inFlight && draft.unknown })
	c.submitComment()
	b.refreshTaskDetail() // Background and ordinary detail refreshes do not resolve a POST.
	waitBrowser(t, fixture.callbacks, func() bool { return !b.detailLoading && b.selectedTaskDetail.CommentCount == 1 })
	if !draft.unknown || c.commentEntry.Text != "Keep this uncertain comment draft" || !c.commentSubmit.Disabled() || posts.Load() != 1 {
		t.Fatal("ordinary refresh hid or repeated the uncertain comment")
	}
	failDetail.Store(true)
	fynetest.Tap(c.commentRefresh)
	waitBrowser(t, fixture.callbacks, func() bool { return !draft.refreshing && strings.Contains(draft.status, "Refresh failed") })
	if !draft.unknown || !c.commentSubmit.Disabled() {
		t.Fatal("failed reconciliation unblocked the comment")
	}
	if _, err := fixture.store.AddTaskComment(context.Background(), "demo", fixture.first.ID, "user", "user", "An external comment after disconnect", nil, nil); err != nil {
		t.Fatal(err)
	}
	serverTitle := "Server title after disconnect"
	if _, err := fixture.store.UpdateTaskWorkflow(context.Background(), "demo", fixture.first.ID, storage.TaskWorkflowUpdate{TaskMetadataUpdate: storage.TaskMetadataUpdate{Title: &serverTitle}}, nil); err != nil {
		t.Fatal(err)
	}
	failDetail.Store(false)
	fynetest.Tap(c.commentRefresh)
	waitBrowser(t, fixture.callbacks, func() bool { return !draft.refreshing && !draft.unknown })
	if c.commentEntry.Text != "Keep this uncertain comment draft" || c.commentSubmit.Disabled() || posts.Load() != 1 {
		t.Fatal("explicit refresh lost the draft or automatically posted it")
	}
	if b.selectedTaskDetail.CommentCount != 2 || b.selectedTaskDetail.Task.Title != serverTitle || b.taskEditor.titleEntry.Text != "Unsaved local title" {
		t.Fatal("explicit refresh left stale details or overwrote unsaved metadata")
	}
}

func TestBrowserUncertainTaskCreationSurvivesRefreshUntilNewRequest(t *testing.T) {
	var posts atomic.Int32
	fixture := startEditorBrowser(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && r.URL.Path == "/v1/projects/demo/tasks" {
				posts.Add(1)
				result := httptest.NewRecorder()
				next.ServeHTTP(result, r)
				http.Error(w, "fixture acknowledgement lost", 503)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	b, c := fixture.browser, fixture.browser.taskComposer
	c.createTitle.SetText("Unconfirmed task request")
	c.createSpec.SetText("Keep the handoff\nwhile its outcome is unknown")
	fynetest.Tap(c.createSubmit)
	draft := c.createDraft("demo")
	waitBrowser(t, fixture.callbacks, func() bool { return !draft.inFlight && draft.state == taskCreateUnknown })
	b.Refresh()
	waitBrowser(t, fixture.callbacks, func() bool { return !b.projectLoading && !activeTaskListLoading(b) && len(b.taskItems) == 3 })
	c.submitCreate()
	if posts.Load() != 1 || draft.state != taskCreateUnknown || c.createTitle.Text != "Unconfirmed task request" || !strings.Contains(c.createSpec.Text, "Keep the handoff") {
		t.Fatal("refresh hid or replayed the unconfirmed create")
	}
	fynetest.Tap(c.createSubmit) // This button now explicitly starts a new request.
	if draft.state != taskCreateReady || c.createTitle.Text != "" || c.createSpec.Text != "" || !c.createSubmit.Disabled() || posts.Load() != 1 {
		t.Fatal("new request did not clear the old operation without sending")
	}
}

func TestBrowserCreatedTaskReceiptStaysWithOriginalProject(t *testing.T) {
	gate := newCommittedTaskResponse(t, http.MethodPost, "/v1/projects/demo/tasks")
	fixture := startEditorBrowser(t, gate.wrap)
	b, c := fixture.browser, fixture.browser.taskComposer
	if err := fixture.store.InsertProject(context.Background(), storage.Project{Ident: "beta", ChannelName: "beta", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	c.createTitle.SetText("Create in demo")
	c.createSpec.SetText("Demo project specification")
	fynetest.Tap(c.createSubmit)
	gate.await(t)
	c.createTitle.SetText("Next unsent demo task")
	b.selectProject("beta")
	c.createTitle.SetText("Unsent beta task")
	gate.unblock()
	draft := c.createDraft("demo")
	waitBrowser(t, fixture.callbacks, func() bool { return !draft.inFlight && draft.state == taskCreateAccepted })
	if b.selectedProject != "beta" || c.createTitle.Text != "Unsent beta task" || draft.createdTaskID == "" || gate.calls.Load() != 1 {
		t.Fatal("late accepted receipt changed the current project draft")
	}
	b.selectProject("demo")
	if c.createTitle.Text != "Next unsent demo task" || c.createSubmit.Text != "Create task" || !c.createdNotice.Visible() {
		t.Fatal("project navigation lost the newer draft or accepted receipt")
	}
	stored, err := fixture.store.Task(context.Background(), "demo", draft.createdTaskID)
	if err != nil || stored.Task.Title != "Create in demo" || stored.Task.OwnerOrigin != nil || stored.Task.Reporter != "user" {
		t.Fatalf("create changed payload or human provenance: %+v %v", stored, err)
	}
}

func TestBrowserCommentAckSurvivesAnOlderDetailCallback(t *testing.T) {
	fixture := startEditorBrowser(t, withoutComposerNavigationStream)
	b, c := fixture.browser, fixture.browser.taskComposer
	oldGeneration := b.taskGen
	oldDetail := *b.selectedTaskDetail
	oldConversations := append([]storage.Conversation(nil), b.conversationItems...)
	c.commentEntry.SetText("Confirmed comment must remain visible")
	fynetest.Tap(c.commentSubmit)
	waitBrowser(t, fixture.callbacks, func() bool {
		return !c.commentDraft("demo", fixture.first.ID).inFlight && c.commentStatus.Text == "Comment posted."
	})
	// This is the same callback an already-running pre-POST detail GET would
	// dispatch. It must not erase the newer acknowledged comment.
	b.applyTaskDetail("demo", fixture.first.ID, oldGeneration, &oldDetail, oldConversations, "", false, nil)
	comments := b.taskComments.Objects
	if len(comments) != 1 || !strings.Contains(browserCardObject(comments[0].(*fyne.Container), 1).(*widget.Label).Text, "Confirmed comment must remain visible") || b.selectedTaskDetail.CommentCount != 1 {
		t.Fatal("old detail callback erased a confirmed comment")
	}
}

func TestBrowserCreateAckSurvivesAnOlderTaskListCallback(t *testing.T) {
	fixture := startEditorBrowser(t, withoutComposerNavigationStream)
	b, c := fixture.browser, fixture.browser.taskComposer
	state := b.taskLists[b.activeWorkspaceID]
	oldWorkspace, oldBinding, oldQuery, oldStatus, oldAllStates := b.activeWorkspaceID, state.bindingGeneration, state.queryGeneration, state.status, state.allStates
	oldItems := append([]storage.TaskSummary(nil), b.taskItems...)
	c.createTitle.SetText("New task must remain discoverable")
	fynetest.Tap(c.createSubmit)
	waitBrowser(t, fixture.callbacks, func() bool { return c.createDraft("demo").state == taskCreateAccepted && len(b.taskItems) == 3 })
	created := c.createDraft("demo").createdTaskID
	b.applyWorkspaceTasks(oldWorkspace, "demo", oldBinding, oldQuery, oldStatus, oldAllStates, oldItems, nil, true)
	if !taskExists(b.taskItems, created) || b.selectedTask != fixture.first.ID {
		t.Fatal("old task-list callback erased the new task or changed selection")
	}
}

// A mutation's own acknowledgement must protect its UI even while the
// independent invalidation stream is unavailable or still reconnecting.
func withoutComposerNavigationStream(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/navigation/stream" {
			http.NotFound(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func TestBrowserComposerLayout(t *testing.T) {
	fixture := startEditorBrowser(t, func(h http.Handler) http.Handler { return h })
	b, c := fixture.browser, fixture.browser.taskComposer
	b.setMainView("Tasks")
	c.createTitle.SetText("Review native conversation delivery")
	c.createSpec.SetText("Inspect the task-linked conversation.\nConfirm retries preserve one prompt and the current draft.")
	c.createGoal.SetText("desktop-parity")
	c.commentEntry.SetText("Checked the native worker reconnect.\nThe queued prompt and unsent draft remain intact.")
	window := fynetest.NewWindow(b.Content())
	defer window.Close()
	window.Resize(fyne.NewSize(1280, 820))
	accordion := findBrowserAccordion(b.Content(), "New task")
	if accordion == nil {
		t.Fatal("missing accordion \"New task\"")
	}
	accordion.Open(0)
	window.Resize(fyne.NewSize(1280, 820))
	b.Content().Refresh()
	file, err := os.Create(filepath.Join(t.TempDir(), "amux-task-composer-preview.png"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := png.Encode(file, window.Canvas().Capture()); err != nil {
		t.Fatal(err)
	}
}

func TestBrowserSettledCreateReceiptIgnoresDuplicateAndResetCallbacks(t *testing.T) {
	fixture := startEditorBrowser(t, withoutComposerNavigationStream)
	b, c := fixture.browser, fixture.browser.taskComposer
	c.createTitle.SetText("An accepted request settles once")
	fynetest.Tap(c.createSubmit)
	draft := c.createDraft("demo")
	waitBrowser(t, fixture.callbacks, func() bool { return draft.state == taskCreateAccepted && !draft.inFlight })
	operation, acceptedID := draft.operationGeneration, draft.createdTaskID
	detail, err := fixture.store.Task(context.Background(), "demo", acceptedID)
	if err != nil {
		t.Fatal(err)
	}
	c.finishCreate(b.activeWorkspaceID, "demo", operation, nil, errors.New("late failure for already accepted request"))
	if draft.state != taskCreateAccepted || draft.createdTaskID != acceptedID {
		t.Fatal("duplicate failure replaced the accepted receipt")
	}
	c.newTaskRequest()
	c.createTitle.SetText("A different unsent request")
	c.finishCreate(b.activeWorkspaceID, "demo", operation, &detail.Task, nil)
	if draft.state != taskCreateReady || draft.createdTaskID != "" || c.createTitle.Text != "A different unsent request" {
		t.Fatal("old callback settled an explicitly reset request")
	}
}

type editorBrowserFixture struct {
	store         *storage.Store
	first, second *storage.Task
	browser       *Browser
	callbacks     *uiCallbacks
}

var openHUDDatabase = testfixture.CloneDatabase(storage.Open)

var editorTasks [2]storage.Task

var openEditorDatabase = testfixture.CloneSeededDatabase(storage.Open, func(ctx context.Context, store *storage.Store) error {
	if err := store.InsertProject(ctx, storage.Project{Ident: "demo", ChannelName: "demo", Kind: "adhoc"}); err != nil {
		return err
	}
	initialSpec := "Initial specification"
	for i, input := range []storage.TaskInsert{
		{Project: "demo", Title: "First", Reporter: "user", Details: &initialSpec},
		{Project: "demo", Title: "Second", Reporter: "user"},
	} {
		task, err := store.InsertTask(ctx, input, nil)
		if err != nil {
			return err
		}
		editorTasks[i] = *task
	}
	return nil
})

func newLocalBrowser(t *testing.T) *Browser {
	t.Helper()
	app := fynetest.NewApp()
	app.Settings().SetTheme(WorkspaceTheme())
	t.Cleanup(app.Quit)
	client, err := gatewayclient.New("https://fixture.example", "editor-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	callbacks := newUICallbacks()
	browser, err := NewBrowser(BrowserConfig{Client: client, Dispatch: callbacks.dispatch})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { browser.Close(); browser.Wait(); callbacks.pump() })
	return browser
}

func startEditorBrowser(t *testing.T, wrap func(http.Handler) http.Handler) editorBrowserFixture {
	t.Helper()
	app := fynetest.NewApp()
	app.Settings().SetTheme(WorkspaceTheme())
	t.Cleanup(app.Quit)
	ctx := context.Background()
	store, err := openEditorDatabase(ctx, filepath.Join(t.TempDir(), "editor.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	first, second := editorTasks[0], editorTasks[1]
	handler, err := server.NewHandler(store, "editor-key")
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(wrap(handler))
	t.Cleanup(host.Close)
	t.Cleanup(func() { handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(ctx) })
	client, err := gatewayclient.New(host.URL, "editor-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	callbacks := newUICallbacks()
	browser, err := NewBrowser(BrowserConfig{Client: client, Project: "demo", Dispatch: callbacks.dispatch})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { browser.Close(); browser.Wait(); callbacks.pump() })
	// These fixtures exercise task details across workflow status changes.
	browser.statusSelect.SetSelected("All")
	browser.Start(ctx)
	waitBrowser(t, callbacks, func() bool { return len(browser.taskItems) == 2 })
	browser.selectTask(first.ID)
	waitBrowser(t, callbacks, func() bool {
		return browser.selectedTaskDetail != nil && browser.selectedTaskDetail.Task.ID == first.ID
	})
	return editorBrowserFixture{store: store, first: &first, second: &second, browser: browser, callbacks: callbacks}
}

// Rust desktop_tasks.rs::posting_a_comment_keeps_metadata_drafts_until_explicit_save_or_cancel,
// adapted to task-linked chat and server-driven detail refreshes.
func TestBrowserEditorPreservesDraftAndSavesOnlyChangedFields(t *testing.T) {
	patches := make(chan map[string]json.RawMessage, 4)
	fixture := startEditorBrowser(t, func(handler http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPatch {
				raw, err := io.ReadAll(r.Body)
				if err != nil {
					http.Error(w, "read error", 400)
					return
				}
				r.Body = io.NopCloser(bytes.NewReader(raw))
				var fields map[string]json.RawMessage
				if err := json.Unmarshal(raw, &fields); err != nil {
					http.Error(w, "invalid edit", 400)
					return
				}
				patches <- fields
			}
			handler.ServeHTTP(w, r)
		})
	})
	ctx := context.Background()
	store, first, second, browser, callbacks := fixture.store, fixture.first, fixture.second, fixture.browser, fixture.callbacks
	editor := browser.taskEditor
	editor.titleEntry.SetText("Unsaved title")
	remoteSpec := json.RawMessage(`"Specification from another user"`)
	if _, err := store.UpdateTaskWorkflow(ctx, "demo", first.ID, storage.TaskWorkflowUpdate{TaskMetadataUpdate: storage.TaskMetadataUpdate{Specification: remoteSpec}}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AddTaskComment(ctx, "demo", first.ID, "user", "user", "New external comment", nil, nil); err != nil {
		t.Fatal(err)
	}
	browser.Refresh()
	waitBrowser(t, callbacks, func() bool { return browser.selectedTaskDetail != nil && browser.selectedTaskDetail.CommentCount == 1 })
	if editor.titleEntry.Text != "Unsaved title" || editor.specificationEntry.Text != "Specification from another user" {
		t.Fatalf("refresh lost draft/fresh fields: %q %q", editor.titleEntry.Text, editor.specificationEntry.Text)
	}
	browser.selectTask(second.ID)
	waitBrowser(t, callbacks, func() bool {
		return browser.selectedTaskDetail != nil && browser.selectedTaskDetail.Task.ID == second.ID
	})
	if editor.titleEntry.Text != "Second" {
		t.Fatalf("wrong task editor: %q", editor.titleEntry.Text)
	}
	browser.selectTask(first.ID)
	waitBrowser(t, callbacks, func() bool {
		return browser.selectedTaskDetail != nil && browser.selectedTaskDetail.Task.ID == first.ID
	})
	if editor.titleEntry.Text != "Unsaved title" {
		t.Fatalf("navigation lost draft: %q", editor.titleEntry.Text)
	}
	fynetest.Tap(editor.save)
	waitBrowser(t, callbacks, func() bool {
		detail, err := store.Task(ctx, "demo", first.ID)
		return err == nil && detail.Task.Title == "Unsaved title"
	})
	select {
	case fields := <-patches:
		if len(fields) != 1 || string(fields["title"]) != `"Unsaved title"` {
			t.Fatalf("save sent untouched fields: %v", fields)
		}
	default:
		t.Fatal("no PATCH captured")
	}
	detail, err := store.Task(ctx, "demo", first.ID)
	if err != nil || detail.Task.Details == nil || *detail.Task.Details != "Specification from another user" {
		t.Fatalf("save overwrote unrelated edit: %+v %v", detail, err)
	}
	waitBrowser(t, callbacks, func() bool { return !editor.titleEntry.Disabled() })
	editor.titleEntry.SetText("Discard this draft")
	fynetest.Tap(editor.cancel)
	if editor.titleEntry.Text != "Unsaved title" {
		t.Fatalf("Cancel did not restore server value: %q", editor.titleEntry.Text)
	}
	captureTaskEditor(t, browser)
}

func captureTaskEditor(t *testing.T, browser *Browser) {
	t.Helper()
	browser.setMainView("Tasks")
	window := fynetest.NewWindow(browser.Content())
	defer window.Close()
	window.Resize(fyne.NewSize(1280, 820))
	window.Resize(fyne.NewSize(1280, 820))
	browser.Content().Refresh()
	file, err := os.Create(filepath.Join(t.TempDir(), "amux-task-editor-preview.png"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := png.Encode(file, window.Canvas().Capture()); err != nil {
		t.Fatal(err)
	}
}

func findBrowserAccordion(object fyne.CanvasObject, title string) *widget.Accordion {
	switch value := object.(type) {
	case *widget.Accordion:
		for _, item := range value.Items {
			if item.Title == title {
				return value
			}
		}
	case *container.Split:
		if found := findBrowserAccordion(value.Leading, title); found != nil {
			return found
		}
		return findBrowserAccordion(value.Trailing, title)
	case *container.Scroll:
		return findBrowserAccordion(value.Content, title)
	case *fyne.Container:
		for _, child := range value.Objects {
			if found := findBrowserAccordion(child, title); found != nil {
				return found
			}
		}
	}
	return nil
}

func TestBrowserEditorDelayedSaveKeepsNewerDetailAndOtherTask(t *testing.T) {
	committed, allowReply := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(allowReply) })
	defer release()
	fixture := startEditorBrowser(t, func(handler http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPatch {
				handler.ServeHTTP(w, r)
				return
			}
			recorded := httptest.NewRecorder()
			handler.ServeHTTP(recorded, r)
			close(committed)
			select {
			case <-allowReply:
			case <-r.Context().Done():
				return
			}
			for key, values := range recorded.Header() {
				for _, value := range values {
					w.Header().Add(key, value)
				}
			}
			w.WriteHeader(recorded.Code)
			_, _ = w.Write(recorded.Body.Bytes())
		})
	})
	browser, callbacks, editor := fixture.browser, fixture.callbacks, fixture.browser.taskEditor
	editor.titleEntry.SetText("Saved title")
	fynetest.Tap(editor.save)
	waitBrowser(t, callbacks, func() bool {
		select {
		case <-committed:
			return true
		default:
			return false
		}
	})
	if _, err := fixture.store.UpdateTaskWorkflow(context.Background(), "demo", fixture.first.ID, storage.TaskWorkflowUpdate{TaskMetadataUpdate: storage.TaskMetadataUpdate{Specification: json.RawMessage(`"Newer remote specification"`)}}, nil); err != nil {
		t.Fatal(err)
	}
	browser.Refresh()
	waitBrowser(t, callbacks, func() bool {
		return browser.selectedTaskDetail != nil && browser.selectedTaskDetail.Task.Details != nil && *browser.selectedTaskDetail.Task.Details == "Newer remote specification"
	})
	browser.selectTask(fixture.second.ID)
	waitBrowser(t, callbacks, func() bool {
		return browser.selectedTaskDetail != nil && browser.selectedTaskDetail.Task.ID == fixture.second.ID
	})
	release()
	sourceKey := taskEditorKey("demo", fixture.first.ID)
	waitBrowser(t, callbacks, func() bool { return !editor.drafts[sourceKey].inFlight })
	if editor.titleEntry.Text != "Second" {
		t.Fatalf("late save corrupted selected task: %q", editor.titleEntry.Text)
	}
	if editor.drafts[sourceKey].specification != "Newer remote specification" {
		t.Fatalf("late save regressed newer detail: %q", editor.drafts[sourceKey].specification)
	}
}

func TestBrowserFilesFollowAttachedWorkspace(t *testing.T) {
	fixture := startEditorBrowser(t, func(next http.Handler) http.Handler { return next })
	b := fixture.browser
	checkout := t.TempDir()
	git := &fakeGitReader{}
	b.gitView.open = func(string) gitReader { return git }
	b.setMainView("Git")
	if err := os.WriteFile(filepath.Join(checkout, "notes.md"), []byte("workspace fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	identity, err := projectid.FromParts(checkout, "")
	if err != nil {
		t.Fatal(err)
	}
	workspace := b.activeWorkspaceID
	if !b.bindWorkspaceCheckoutWithOrigin(workspace, b.workspaceBindingGeneration[workspace], "demo", identity.Directory, nil) {
		t.Fatal("attach fixture checkout")
	}
	pane := b.workspaceFiles
	waitBrowser(t, fixture.callbacks, func() bool { return len(pane.visible) > 0 })
	previewStarted, releasePreview := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releasePreview) }) }
	t.Cleanup(release)
	readPreview := pane.readPreview
	pane.readPreview = func(ctx context.Context, root, relative string) (string, error) {
		close(previewStarted)
		select {
		case <-releasePreview:
			return readPreview(ctx, root, relative)
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	for i, entry := range pane.visible {
		if entry.name == "notes.md" {
			pane.list.Select(i)
			break
		}
	}
	waitBrowser(t, fixture.callbacks, func() bool {
		select {
		case <-previewStarted:
			return true
		default:
			return false
		}
	})
	if err := os.WriteFile(filepath.Join(checkout, "pending.txt"), []byte("new change"), 0600); err != nil {
		t.Fatal(err)
	}
	git.mu.Lock()
	git.repo.Changes = []worktrees.FileChange{{Status: "??", Path: "pending.txt"}}
	git.mu.Unlock()
	b.refreshGitView()
	waitBrowser(t, fixture.callbacks, func() bool { return len(b.gitView.commits) == 1 })
	if pane.selected != "notes.md" || pane.preview.Text != "Loading preview…" {
		t.Fatalf("refreshing Git replaced the pending Files preview: %q", pane.preview.Text)
	}
	release()
	waitBrowser(t, fixture.callbacks, func() bool { return pane.preview.Text == "workspace fixture" })
	pane.readPreview = readPreview
	b.addWorkspace()
	if pane.workspace != b.activeWorkspaceID || pane.rootPath != "" || pane.preview.Text != "" {
		t.Fatal("new workspace retained the previous checkout or preview")
	}
	b.selectWorkspace(workspace)
	waitBrowser(t, fixture.callbacks, func() bool {
		return pane.workspace == workspace && pane.rootPath == identity.Directory && len(pane.visible) > 0
	})
}

func TestBrowserKeepsChatDraftAcrossTasksAndDiscoversNewConversations(t *testing.T) {
	a := fynetest.NewApp()
	a.Settings().SetTheme(WorkspaceTheme())
	t.Cleanup(a.Quit)
	ctx := context.Background()
	s, err := openHUDDatabase(ctx, filepath.Join(t.TempDir(), "browser.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if err := s.InsertProject(ctx, storage.Project{Ident: "demo", ChannelName: "demo", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	first, err := s.InsertTask(ctx, storage.TaskInsert{Project: "demo", Title: "First task", Reporter: "user"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.InsertTask(ctx, storage.TaskInsert{Project: "demo", Title: "Second task", Reporter: "user"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	owner := agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "codex", OS: "linux"}
	c1, err := s.CreateConversation(ctx, "demo", first.ID, &owner)
	if err != nil {
		t.Fatal(err)
	}
	c2, err := s.CreateConversation(ctx, "demo", second.ID, &owner)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.BindConversationSession(ctx, "demo", c1.ID, "browser-preview-native", &owner); err != nil {
		t.Fatal(err)
	}
	for _, event := range []conversation.Event{
		{Kind: "user_message", SessionID: "browser-preview-native", Text: "Review the Go migration"},
		{Kind: "text_delta", SessionID: "browser-preview-native", MessageID: "answer", Text: "Checking task state and native provider integration."},
		{Kind: "tool_call", SessionID: "browser-preview-native", ToolCallID: "inspect", Title: "Inspect changed files", Status: "completed", Data: json.RawMessage(`{"files":["storage/assignment.go","desktop/hud/browser.go"]}`)},
		{Kind: "turn_completed", SessionID: "browser-preview-native", Status: "end_turn"},
	} {
		if _, err := s.AppendConversationEvent(ctx, "demo", c1.ID, uuid.NewString(), event, &owner); err != nil {
			t.Fatal(err)
		}
	}
	h, err := server.NewHandler(s, "browser-key")
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(h)
	t.Cleanup(host.Close)
	t.Cleanup(func() { h.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(ctx) })
	client, err := gatewayclient.New(host.URL, "browser-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	queue := newUICallbacks()
	b, err := NewBrowser(BrowserConfig{Client: client, Dispatch: queue.dispatch})
	if err != nil {
		t.Fatal(err)
	}
	window := fynetest.NewWindow(b.Content())
	window.Resize(fyne.NewSize(1280, 820))
	t.Cleanup(window.Close)
	t.Cleanup(func() { b.Close(); b.Wait(); queue.pump() })
	b.Start(ctx)
	wait := func(label string, condition func() bool) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			queue.pump()
			if condition() {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("browser did not %s", label)
	}
	wait("load queued tasks in the initial status", func() bool { return b.selectedProject == "demo" && len(b.visibleTasks) == 2 })
	captureHUDState(t, "queue", window.Canvas())
	selectTask := func(id string) {
		t.Helper()
		for i, task := range b.visibleTasks {
			if task.ID == id {
				b.tasks.Select(i)
				return
			}
		}
		t.Fatalf("task %s missing", id)
	}
	selectConversation := func(id string) {
		t.Helper()
		for _, c := range b.conversationItems {
			if c.ID == id {
				b.openConversation(c)
				return
			}
		}
		t.Fatalf("conversation %s missing", id)
	}
	selectProject := func(id string) {
		t.Helper()
		for i, project := range b.visibleProjects {
			if project.Ident == id {
				b.projects.Select(i)
				return
			}
		}
		t.Fatalf("project %s missing from rail", id)
	}
	selectTask(first.ID)
	wait("load first conversation", func() bool { return len(b.conversationItems) == 1 && b.conversationItems[0].ID == c1.ID })
	captureHUDState(t, "selected-task", window.Canvas())
	if b.taskTabs.SelectedIndex() != 0 {
		t.Fatalf("initial task tab = %d", b.taskTabs.SelectedIndex())
	}
	b.taskTabs.SelectIndex(1)
	if b.selectedConversation != c1.ID || !strings.Contains(b.taskOutputMeta.Text, "Time since last update:") {
		t.Fatalf("Output tab opened %q with metadata %q", b.selectedConversation, b.taskOutputMeta.Text)
	}
	firstChat := b.chats[chatKey("demo", c1.ID)]
	if firstChat == nil {
		t.Fatal("first chat did not open")
	}
	firstChat.composer.SetText("Draft survives navigation")
	if b.taskDetailPage.Visible() || !b.taskChatPage.Visible() {
		t.Fatal("chat must replace the entire task detail pane")
	}
	b.taskTabs.SelectIndex(0)
	if !b.taskDetailPage.Visible() || b.taskChatPage.Visible() {
		t.Fatal("Back did not restore task details")
	}
	selectConversation(c1.ID)
	selectTask(first.ID)
	if !b.taskDetailPage.Visible() || b.taskChatPage.Visible() {
		t.Fatal("selecting the same task did not restore task details")
	}
	selectConversation(c1.ID)
	selectTask(second.ID)
	wait("load second conversation", func() bool { return len(b.conversationItems) == 1 && b.conversationItems[0].ID == c2.ID })
	selectConversation(c2.ID)
	if b.selectedConversation != c2.ID {
		t.Fatal("same-index conversation click did not open the new task chat")
	}
	selectTask(first.ID)
	wait("return to first task", func() bool { return len(b.conversationItems) == 1 && b.conversationItems[0].ID == c1.ID })
	selectConversation(c1.ID)
	if b.chats[chatKey("demo", c1.ID)] != firstChat || firstChat.composer.Text != "Draft survives navigation" {
		t.Fatal("navigation replaced the cached chat or its draft")
	}
	if reopened, err := s.CreateConversation(ctx, "demo", first.ID, &owner); err != nil || reopened.ID != first.ID {
		t.Fatalf("reopening created another task thread: %+v %v", reopened, err)
	}
	b.Refresh()
	wait("preserve the canonical task thread on refresh", func() bool { return len(b.conversationItems) == 1 && b.conversationItems[0].ID == first.ID })
	if b.selectedConversation != c1.ID || firstChat.composer.Text != "Draft survives navigation" {
		t.Fatal("refresh discarded current chat selection or draft")
	}
	queue.pump()
	if err := writeHUDPNG(window.Canvas(), filepath.Join(t.TempDir(), "amux-browser-integration-preview.png")); err != nil {
		t.Fatal(err)
	}
	standalone := registeredDesktopConversation(t, s, "demo")
	rail, offset := b.root.Leading, b.root.Offset
	// A run link opens Task output with its task, whichever view is showing.
	b.backToTaskDetail()
	b.setMainView("Chat")
	for _, conversation := range b.conversationItems {
		if conversation.ID == c1.ID {
			b.openTaskOutput(conversation)
			break
		}
	}
	if b.mainView != "Tasks" || !b.taskChatPage.Visible() || b.selectedConversation != c1.ID || b.selection.ProjectConversation == c1.ID {
		t.Fatal("task run link did not open Task output with its task")
	}
	b.setMainView("Chat")
	wait("list chat threads without task output", func() bool {
		return !b.projectConversationsLoading && len(b.projectConversationItems) == 1 && b.projectConversationItems[0].ID == standalone.ID
	})
	if b.root.Leading != rail || b.root.Offset != offset {
		t.Fatal("Conversations changed the Projects rail or its width")
	}
	for i, chat := range b.conversationHistory {
		if chat.ID == standalone.ID {
			b.projectConversationList.Select(i)
			break
		}
	}
	if b.mainView != "Chat" || b.chats[chatKey("demo", standalone.ID)] == nil {
		t.Fatal("standalone chat did not open in the Conversations view")
	}
	if err := s.InsertProject(ctx, storage.Project{Ident: "other", ChannelName: "internal", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	wait("settle the previous project refresh", func() bool { return !b.projectLoading })
	b.Refresh()
	wait("discover the new project in the rail", func() bool {
		return !b.projectLoading && projectExists(b.projectItems, "other") && projectExists(b.visibleProjects, "other")
	})
	b.setMainView("Tasks")
	selectProject("other")
	b.setMainView("Chat")
	wait("load conversation list for the new project", func() bool { return b.selectedProject == "other" && !b.projectConversationsLoading })
	if len(b.projectConversationItems) != 0 {
		t.Fatalf("conversation list leaked across projects: %+v", b.projectConversationItems)
	}
	if _, empty := b.standaloneChatHost.Objects[0].(*widget.Label); !empty {
		t.Fatal("the previous project's transcript stayed open")
	}
	selectProject("demo")
	if b.selectedProject != "demo" || b.chats[chatKey("demo", c1.ID)] != firstChat || firstChat.composer.Text != "Draft survives navigation" {
		t.Fatal("project navigation replaced the cached chat or its draft")
	}
}

func registeredDesktopConversation(t *testing.T, store *storage.Store, project string) *storage.Conversation {
	t.Helper()
	owner := agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "codex", OS: "linux"}
	const principal = "desktop-agent-host"
	ctx := auth.WithEnrolledMachine(auth.WithPrincipal(t.Context(), principal), principal)
	slot := 1
	target, err := store.RegisterTarget(ctx, project, storage.TargetRegistration{Origin: owner, Generation: owner.InstanceID, Slot: &slot}, time.Now())
	if err != nil || target.Agent == nil {
		t.Fatalf("register agent: %+v %v", target, err)
	}
	thread, err := store.CreateConversationWithPrincipal(ctx, project, "", &owner, nil, principal)
	if err != nil || thread.ID != target.Agent.ID {
		t.Fatalf("open agent thread: %+v %v", thread, err)
	}
	return thread
}

func TestConversationWindowRefreshIncludesIDsInsertedWithinLoadedRange(t *testing.T) {
	ids := make([]string, 150)
	for i := range ids {
		ids[i] = fmt.Sprintf("id-%03d", i)
	}
	var inserted bool
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/conversations") {
			http.NotFound(w, r)
			return
		}
		current := append([]string(nil), ids...)
		if inserted {
			current = append(current, "id-050a")
		}
		sort.Strings(current)
		after := r.URL.Query().Get("after_id")
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		page := make([]storage.Conversation, 0, limit)
		for _, id := range current {
			if id <= after {
				continue
			}
			page = append(page, storage.Conversation{ID: id, ProjectIdent: "demo", TaskID: "task", Provider: "codex"})
			if len(page) == limit {
				break
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(page)
	}))
	defer host.Close()
	client, err := gatewayclient.New(host.URL, "browser-test", host.Client())
	if err != nil {
		t.Fatal(err)
	}
	first, _, more, err := loadConversationWindow(context.Background(), client, "demo", "task", 150)
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 150 || !more {
		t.Fatalf("initial loaded window len=%d more=%t", len(first), more)
	}
	inserted = true
	refreshed, _, more, err := loadConversationWindow(context.Background(), client, "demo", "task", len(first))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, item := range refreshed {
		if item.ID == "id-050a" {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("refresh skipped a conversation inserted inside the previously loaded ID range")
	}
	if len(refreshed) != 150 || !more {
		t.Fatalf("refreshed loaded window len=%d more=%t", len(refreshed), more)
	}
}

func TestBrowserFencesOutOfOrderProjectTaskResponses(t *testing.T) {
	app := fynetest.NewApp()
	t.Cleanup(app.Quit)
	alphaStarted, releaseAlpha := make(chan struct{}, 1), make(chan struct{})
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/v1/projects":
			_ = json.NewEncoder(w).Encode([]storage.ProjectOverview{{Project: storage.Project{Ident: "alpha"}}, {Project: storage.Project{Ident: "beta"}}})
		case strings.HasSuffix(r.URL.Path, "/tasks"):
			if strings.Contains(r.URL.Path, "/alpha/") {
				select {
				case alphaStarted <- struct{}{}:
				default:
				}
				<-releaseAlpha // Return after the newer project response to exercise the generation fence.
				_ = json.NewEncoder(w).Encode([]storage.TaskSummary{{ID: "alpha-task", Title: "Alpha task", Status: "todo"}})
				return
			}
			_ = json.NewEncoder(w).Encode([]storage.TaskSummary{{ID: "beta-task", Title: "Beta task", Status: "todo"}})
		case strings.HasSuffix(r.URL.Path, "/conversations"):
			_ = json.NewEncoder(w).Encode([]storage.Conversation{})
		case strings.Contains(r.URL.Path, "/tasks/"):
			id := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
			_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "project_ident": "beta", "title": "Beta task", "status": "todo", "specification": "", "comments": []storage.TaskComment{}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer host.Close()
	client, err := gatewayclient.New(host.URL, "browser-test", host.Client())
	if err != nil {
		t.Fatal(err)
	}
	callbacks := newUICallbacks()
	browser, err := NewBrowser(BrowserConfig{Client: client, Project: "beta", Dispatch: callbacks.dispatch})
	if err != nil {
		t.Fatal(err)
	}
	browser.Start(context.Background())
	waitBrowser(t, callbacks, func() bool {
		return browser.selectedProject == "beta" && len(browser.taskItems) == 1 && browser.taskItems[0].ID == "beta-task"
	})
	callbacks.dispatch(func() { browser.projects.Select(0) })
	deadline := time.Now().Add(3 * time.Second)
	for {
		callbacks.pump()
		select {
		case <-alphaStarted:
			goto alphaLoading
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("alpha task request did not start")
		}
		time.Sleep(5 * time.Millisecond)
	}
alphaLoading:
	callbacks.dispatch(func() { browser.projects.Select(1) })
	waitBrowser(t, callbacks, func() bool {
		return browser.selectedProject == "beta" && len(browser.taskItems) == 1 && browser.taskItems[0].ID == "beta-task"
	})
	close(releaseAlpha)
	time.Sleep(30 * time.Millisecond)
	callbacks.pump()
	if browser.selectedProject != "beta" || len(browser.taskItems) != 1 || browser.taskItems[0].ID != "beta-task" {
		t.Fatal("late alpha response retargeted beta task results")
	}
	browser.Close()
	browser.Wait()
	callbacks.pump()
}

func TestBrowserCloseCancelsSlowLoadsAndWaitDrains(t *testing.T) {
	app := fynetest.NewApp()
	t.Cleanup(app.Quit)
	started, canceled := make(chan struct{}, 1), make(chan struct{})
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/projects" {
			started <- struct{}{}
			<-r.Context().Done()
			close(canceled)
			return
		}
		http.NotFound(w, r)
	}))
	defer host.Close()
	client, err := gatewayclient.New(host.URL, "browser-test", host.Client())
	if err != nil {
		t.Fatal(err)
	}
	callbacks := newUICallbacks()
	browser, err := NewBrowser(BrowserConfig{Client: client, Dispatch: callbacks.dispatch})
	if err != nil {
		t.Fatal(err)
	}
	browser.Start(context.Background())
	deadline := time.Now().Add(3 * time.Second)
	for {
		callbacks.pump()
		select {
		case <-started:
			goto requestStarted
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("slow project request did not start")
		}
		time.Sleep(5 * time.Millisecond)
	}
requestStarted:
	browser.Close()
	drained := make(chan struct{})
	go func() { browser.Wait(); close(drained) }()
	select {
	case <-drained:
	case <-time.After(3 * time.Second):
		t.Fatal("browser Wait did not drain canceled request and refresh loop")
	}
	select {
	case <-canceled:
	case <-time.After(3 * time.Second):
		t.Fatal("Close did not cancel the in-flight project request")
	}
	callbacks.pump()
}

func browserPluginControlsReady(p *pluginSettingsPanel) bool {
	if len(p.checks) != len(storage.SwitchablePluginIDs()) {
		return false
	}
	for _, id := range storage.SwitchablePluginIDs() {
		if p.checks[id] == nil || p.checks[id].Disabled() {
			return false
		}
	}
	return true
}

func loadBrowserPluginControls(t *testing.T, fixture editorBrowserFixture) *pluginSettingsPanel {
	t.Helper()
	p := fixture.browser.pluginSettings
	p.accordion.Open(0)
	if !p.refresh.Disabled() {
		fynetest.Tap(p.refresh)
	}
	waitBrowser(t, fixture.callbacks, func() bool { return browserPluginControlsReady(p) })
	return p
}

func TestBrowserPluginSettingReceiptPreservesTaskDraftsAndDoesNotEmitLoadWrites(t *testing.T) {
	gate := newCommittedTaskResponse(t, http.MethodPut, "/v1/plugins/review")
	fixture := startEditorBrowser(t, gate.wrap)
	p := loadBrowserPluginControls(t, fixture)
	if gate.calls.Load() != 0 {
		t.Fatal("loading settings emitted a write")
	}
	b := fixture.browser
	b.taskEditor.titleEntry.SetText("Unsaved title while configuring the server")
	b.taskComposer.commentEntry.SetText("Unsent comment while configuring the server")
	fynetest.Tap(p.checks["review"])
	gate.await(t)
	stored, err := fixture.store.PluginEnabled(context.Background(), "review")
	if err != nil || stored {
		t.Fatalf("server did not commit the requested disable: %v %v", stored, err)
	}
	if !p.checks["review"].Disabled() {
		t.Fatal("pending setting permits another mutation")
	}
	fynetest.Tap(p.checks["review"])
	b.selectTask(fixture.second.ID)
	waitBrowser(t, fixture.callbacks, func() bool { return b.selectedTaskDetail != nil && b.selectedTaskDetail.Task.ID == fixture.second.ID })
	gate.unblock()
	waitBrowser(t, fixture.callbacks, func() bool { return browserPluginControlsReady(p) && !p.checks["review"].Checked })
	if b.selectedTask != fixture.second.ID || gate.calls.Load() != 1 {
		t.Fatal("server setting receipt retargeted a task or repeated its write")
	}
	b.selectTask(fixture.first.ID)
	waitBrowser(t, fixture.callbacks, func() bool { return b.selectedTaskDetail != nil && b.selectedTaskDetail.Task.ID == fixture.first.ID })
	if b.taskEditor.titleEntry.Text != "Unsaved title while configuring the server" || b.taskComposer.commentEntry.Text != "Unsent comment while configuring the server" {
		t.Fatal("server settings changed task drafts")
	}
	fynetest.Tap(p.refresh)
	waitBrowser(t, fixture.callbacks, func() bool { return browserPluginControlsReady(p) })
	if p.checks["review"].Checked || gate.calls.Load() != 1 {
		t.Fatal("explicit load lost the acknowledged state or emitted a write")
	}
}

func TestBrowserPluginSettingBadAcknowledgementRequiresSuccessfulExplicitRefresh(t *testing.T) {
	var puts atomic.Int32
	var failLoad atomic.Bool
	fixture := startEditorBrowser(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet && r.URL.Path == "/v1/plugins" && failLoad.Load() {
				http.Error(w, "synthetic unavailable settings", http.StatusServiceUnavailable)
				return
			}
			if r.Method == http.MethodPut && r.URL.Path == "/v1/plugins/review" {
				puts.Add(1)
				recorder := httptest.NewRecorder()
				next.ServeHTTP(recorder, r)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"id":"notifier","enabled":false}`))
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	p := loadBrowserPluginControls(t, fixture)
	fynetest.Tap(p.checks["review"])
	waitBrowser(t, fixture.callbacks, func() bool {
		return !p.refresh.Disabled() && !browserPluginControlsReady(p) && strings.TrimSpace(p.status.Text) != ""
	})
	fynetest.Tap(p.checks["review"])
	if puts.Load() != 1 {
		t.Fatal("unconfirmed plugin update was replayed")
	}
	fixture.browser.refreshOnUI()
	waitBrowser(t, fixture.callbacks, func() bool { return !fixture.browser.projectLoading })
	if browserPluginControlsReady(p) || puts.Load() != 1 {
		t.Fatal("background navigation refresh cleared plugin write uncertainty")
	}
	failLoad.Store(true)
	fynetest.Tap(p.refresh)
	waitBrowser(t, fixture.callbacks, func() bool { return !p.refresh.Disabled() })
	if browserPluginControlsReady(p) {
		t.Fatal("failed reload cleared write uncertainty")
	}
	failLoad.Store(false)
	fynetest.Tap(p.refresh)
	waitBrowser(t, fixture.callbacks, func() bool { return browserPluginControlsReady(p) })
	if p.checks["review"].Checked || puts.Load() != 1 {
		t.Fatal("reconciliation missed the committed setting or repeated the write")
	}
}

func TestBrowserNavigationStreamRefreshesReconnectsAndCancels(t *testing.T) {
	app := fynetest.NewApp()
	t.Cleanup(app.Quit)
	var projectRequests atomic.Int32
	var streamConnections atomic.Int32
	change := make(chan struct{}, 1)
	restore := make(chan struct{})
	connected := make(chan int, 4)
	streamCanceled := make(chan struct{}, 2)
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/projects":
			projectRequests.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode([]any{})
		case "/v1/navigation/stream":
			if r.Header.Get("Authorization") != "Bearer browser-test" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			conn, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer conn.CloseNow()
			index := int(streamConnections.Add(1))
			if index == 2 {
				select {
				case <-restore:
				case <-r.Context().Done():
					return
				}
			}
			if wsjson.Write(r.Context(), conn, map[string]any{"version": 1, "type": "ready"}) != nil {
				return
			}
			connected <- index
			if index == 1 {
				select {
				case <-change:
					_ = wsjson.Write(r.Context(), conn, map[string]any{"version": 1, "type": "changed"})
					return // Drop the wire to make the browser reconnect.
				case <-r.Context().Done():
					streamCanceled <- struct{}{}
					return
				}
			}
			<-conn.CloseRead(r.Context()).Done()
			streamCanceled <- struct{}{}
		default:
			http.NotFound(w, r)
		}
	}))
	defer host.Close()
	client, err := gatewayclient.New(host.URL, "browser-test", host.Client())
	if err != nil {
		t.Fatal(err)
	}
	callbacks := newUICallbacks()
	browser, err := NewBrowser(BrowserConfig{Client: client, Dispatch: callbacks.dispatch})
	if err != nil {
		t.Fatal(err)
	}
	browser.navigationRefreshWindow = 25 * time.Millisecond
	browser.navigationRetryDelay = 10 * time.Millisecond
	browser.Start(context.Background())
	t.Cleanup(func() { browser.Close(); browser.Wait(); callbacks.pump() })

	waitBrowser(t, callbacks, func() bool { return projectRequests.Load() >= 1 })
	select {
	case index := <-connected:
		if index != 1 {
			t.Fatalf("first stream connection index = %d", index)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("browser did not connect to navigation stream")
	}
	change <- struct{}{}
	waitBrowser(t, callbacks, func() bool {
		return browser.navigationReconnecting && strings.Contains(browser.headerGateway.Text, "reconnecting")
	})
	close(restore)
	waitBrowser(t, callbacks, func() bool { return projectRequests.Load() >= 2 })
	select {
	case index := <-connected:
		if index != 2 {
			t.Fatalf("reconnected stream index = %d", index)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("browser did not reconnect after the dropped stream")
	}
	// Ready on the replacement connection forces a full reload. It coalesces
	// with the preceding change when both arrive inside the one-second window.
	waitBrowser(t, callbacks, func() bool { return projectRequests.Load() >= 2 && !browser.navigationReconnecting })

	browser.Close()
	drained := make(chan struct{})
	go func() { browser.Wait(); close(drained) }()
	select {
	case <-drained:
	case <-time.After(3 * time.Second):
		t.Fatal("Wait did not join the navigation stream and refresh worker")
	}
	select {
	case <-streamCanceled:
	case <-time.After(3 * time.Second):
		t.Fatal("closing the browser did not cancel the active stream")
	}
}

func TestBrowserPollsProjectsWhenGatewayHasNoNavigationStream(t *testing.T) {
	app := fynetest.NewApp()
	t.Cleanup(app.Quit)
	var projectRequests atomic.Int32
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer browser-test" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/v1/projects":
			projectRequests.Add(1)
			_, _ = w.Write([]byte("[]"))
		case "/v1/presence/summary":
			_, _ = w.Write([]byte("{}"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer host.Close()
	client, err := gatewayclient.New(host.URL, "browser-test", host.Client())
	if err != nil {
		t.Fatal(err)
	}
	callbacks := newUICallbacks()
	browser, err := NewBrowser(BrowserConfig{Client: client, Dispatch: callbacks.dispatch})
	if err != nil {
		t.Fatal(err)
	}
	browser.navigationRefreshWindow = 25 * time.Millisecond
	browser.Start(context.Background())
	t.Cleanup(func() { browser.Close(); browser.Wait(); callbacks.pump() })
	waitBrowser(t, callbacks, func() bool {
		return projectRequests.Load() >= 2 && strings.Contains(browser.headerGateway.Text, "Gateway: connected")
	})
}

func TestBrowserTaskWindowDetachRedockPreservesState(t *testing.T) {
	fixture := startEditorBrowser(t, func(next http.Handler) http.Handler { return next })
	b, callbacks := fixture.browser, fixture.callbacks
	b.taskWindowFactory = fyne.CurrentApp().NewWindow
	owner := agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "codex", OS: "linux"}
	conversation, err := fixture.store.CreateConversation(context.Background(), "demo", fixture.first.ID, &owner)
	if err != nil {
		t.Fatal(err)
	}
	b.selectTask(fixture.second.ID)
	waitBrowser(t, callbacks, func() bool { return b.selectedTaskDetail != nil && b.selectedTaskDetail.Task.ID == fixture.second.ID })
	b.selectTask(fixture.first.ID)
	waitBrowser(t, callbacks, func() bool {
		return b.selectedTaskDetail != nil && b.selectedTaskDetail.Task.ID == fixture.first.ID && len(b.conversationItems) == 1 && b.conversationItems[0].ID == conversation.ID
	})
	b.openConversation(*conversation)
	chat := b.chats[chatKey("demo", conversation.ID)]
	if chat == nil {
		t.Fatal("synthetic task conversation did not open")
	}
	waitBrowser(t, callbacks, func() bool {
		chat.mu.Lock()
		defer chat.mu.Unlock()
		return chat.started && chat.ctx != nil
	})
	chat.mu.Lock()
	chatContext := chat.ctx
	chat.mu.Unlock()
	b.taskEditor.titleEntry.SetText("Unsaved task title")
	draft := b.taskWorkflow.currentDraft()
	draft.reviewAction = "Keep this workflow draft"
	state := b.taskLists[b.activeWorkspaceID]
	editor, workflow, chatHost := b.taskEditor, b.taskWorkflow, b.chatHost
	chatCount := len(b.chats)

	b.toggleTaskWindow()
	window := b.taskWindow
	if window == nil || b.taskPaneHost.Trailing == b.taskPane {
		t.Fatal("task content did not move into a child window")
	}
	if window.Content() != b.taskPane {
		t.Fatal("child window does not own the existing task pane")
	}
	if b.selectedTask != fixture.first.ID || b.taskEditor.titleEntry.Text != "Unsaved task title" || b.taskWorkflow.currentDraft().reviewAction != "Keep this workflow draft" {
		t.Fatal("detaching changed selected task or its drafts")
	}
	if b.taskLists[b.activeWorkspaceID] != state || b.taskEditor != editor || b.taskWorkflow != workflow || b.chatHost != chatHost || len(b.chats) != chatCount || b.chats[chatKey("demo", conversation.ID)] != chat {
		t.Fatal("detaching replaced Browser task or conversation runtime state")
	}
	chat.mu.Lock()
	chatContextPreserved := chat.ctx == chatContext && chat.started && !chat.closing
	chat.mu.Unlock()
	if !chatContextPreserved {
		t.Fatal("detaching interrupted the live task conversation")
	}

	window.Close()
	callbacks.pump()
	if b.taskWindow != nil || b.taskPaneHost.Trailing != b.taskPane {
		t.Fatal("native child close did not redock tasks into the parent")
	}
	if b.selectedTask != fixture.first.ID || b.taskEditor.titleEntry.Text != "Unsaved task title" || b.taskWorkflow.currentDraft().reviewAction != "Keep this workflow draft" {
		t.Fatal("redocking changed selected task or its drafts")
	}
	chat.mu.Lock()
	chatContextPreserved = chat.ctx == chatContext && chat.started && !chat.closing
	chat.mu.Unlock()
	if !chatContextPreserved {
		t.Fatal("redocking interrupted the live task conversation")
	}

	b.toggleTaskWindow()
	if b.taskWindow == nil {
		t.Fatal("tasks could not be detached again")
	}
	child := b.taskWindow
	b.Close()
	callbacks.pump()
	b.toggleTaskWindow()
	if b.taskWindow != nil {
		t.Fatal("Browser shutdown left or reopened a child task window")
	}
	if child.Content() == b.taskPane {
		t.Fatal("Browser shutdown left the task pane attached to the child window")
	}
}

func cancelWorkflowFixtureTask(t *testing.T, fixture editorBrowserFixture) {
	t.Helper()
	actor := &agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "codex", OS: "linux"}
	if _, err := fixture.store.CancelTask(context.Background(), "demo", fixture.first.ID, "No longer needed", json.RawMessage(`null`), actor); err != nil {
		t.Fatal(err)
	}
}

func TestBrowserWorkflowParkResumeAndClosePreserveOtherDrafts(t *testing.T) {
	fixture := startEditorBrowser(t, withoutComposerNavigationStream)
	b, w := fixture.browser, fixture.browser.taskWorkflow
	b.taskEditor.titleEntry.SetText("Unsaved metadata title")
	b.taskComposer.commentEntry.SetText("Unsent comment while deciding")
	w.reviewAction.SetText("Review the proposed deletion before continuing")
	fynetest.Tap(w.park)
	waitBrowser(t, fixture.callbacks, func() bool { return !w.currentDraft().inFlight && b.selectedTaskDetail.Task.Status == "user_review" })
	if w.resume.Hidden || w.resume.Disabled() {
		t.Fatal("parked work cannot return to the queue")
	}
	fynetest.Tap(w.resume)
	waitBrowser(t, fixture.callbacks, func() bool { return !w.currentDraft().inFlight && b.selectedTaskDetail.Task.Status == "todo" })
	fynetest.Tap(w.close)
	waitBrowser(t, fixture.callbacks, func() bool { return !w.currentDraft().inFlight && b.selectedTaskDetail.Task.Status == "done" })
	if b.taskEditor.titleEntry.Text != "Unsaved metadata title" || b.taskComposer.commentEntry.Text != "Unsent comment while deciding" {
		t.Fatal("workflow action saved or discarded another draft")
	}
	stored, err := fixture.store.Task(context.Background(), "demo", fixture.first.ID)
	if err != nil || stored.Task.Title != "First" || stored.Task.Status != "done" || stored.Task.DoneAt == nil || stored.Task.OwnerOrigin != nil || stored.Task.ReviewAction != nil {
		t.Fatalf("unexpected human workflow effect: %+v %v", stored, err)
	}
}

func TestBrowserDelayedMetadataAckCannotUndoClosedTaskStatus(t *testing.T) {
	gate := newCommittedTaskResponse(t, http.MethodPatch, "")
	fixture := startEditorBrowser(t, func(h http.Handler) http.Handler { return gate.wrap(withoutComposerNavigationStream(h)) })
	gate.path = "/v1/projects/demo/tasks/" + fixture.first.ID
	b, w := fixture.browser, fixture.browser.taskWorkflow
	b.taskEditor.titleEntry.SetText("Explicitly saved metadata")
	fynetest.Tap(b.taskEditor.save)
	gate.await(t)
	fynetest.Tap(w.close)
	waitBrowser(t, fixture.callbacks, func() bool { return b.selectedTaskDetail.Task.Status == "done" && !w.currentDraft().inFlight })
	gate.unblock()
	waitBrowser(t, fixture.callbacks, func() bool { return !b.taskEditor.drafts[taskEditorKey("demo", fixture.first.ID)].inFlight })
	if b.selectedTaskDetail.Task.Status != "done" || b.taskEditor.titleEntry.Text != "Explicitly saved metadata" {
		t.Fatal("older metadata acknowledgement undid the workflow result")
	}
	stored, err := fixture.store.Task(context.Background(), "demo", fixture.first.ID)
	if err != nil || stored.Task.Status != "done" || stored.Task.Title != "Explicitly saved metadata" {
		t.Fatalf("wrong combined mutation effect: %+v %v", stored, err)
	}
}

func TestBrowserUnknownWorkflowRefreshSettlesEvenAfterNavigation(t *testing.T) {
	gate := newCommittedTaskResponse(t, http.MethodGet, "")
	var writes atomic.Int32
	fixture := startEditorBrowser(t, func(next http.Handler) http.Handler {
		api := withoutComposerNavigationStream(next)
		return gate.wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPatch {
				writes.Add(1)
				recorder := httptest.NewRecorder()
				api.ServeHTTP(recorder, r)
				http.Error(w, "fixture lost acknowledgement", 503)
				return
			}
			api.ServeHTTP(w, r)
		}))
	})
	b, w := fixture.browser, fixture.browser.taskWorkflow
	fynetest.Tap(w.close)
	draft := w.currentDraft()
	waitBrowser(t, fixture.callbacks, func() bool { return !draft.inFlight && draft.unknown })
	w.submit("close")
	if writes.Load() != 1 {
		t.Fatal("uncertain workflow update was replayed")
	}
	gate.path = "/v1/projects/demo/tasks/" + fixture.first.ID
	fynetest.Tap(w.refresh)
	gate.await(t)
	b.selectTask(fixture.second.ID)
	waitBrowser(t, fixture.callbacks, func() bool { return b.selectedTaskDetail != nil && b.selectedTaskDetail.Task.ID == fixture.second.ID })
	gate.unblock()
	waitBrowser(t, fixture.callbacks, func() bool { return !draft.resolving })
	if b.selectedTask != fixture.second.ID {
		t.Fatal("offscreen refresh retargeted the current task")
	}
	b.selectTask(fixture.first.ID)
	waitBrowser(t, fixture.callbacks, func() bool { return b.selectedTaskDetail != nil && b.selectedTaskDetail.Task.ID == fixture.first.ID })
	if draft.resolving || draft.unknown || b.selectedTaskDetail.Task.Status != "done" || writes.Load() != 1 {
		t.Fatal("completed offscreen reconciliation stayed stuck or repeated the write")
	}
}

func TestBrowserCancellationReportIsReadOnlyAndDoesNotClaimExecutorStopped(t *testing.T) {
	var cancellationWrites atomic.Int32
	fixture := startEditorBrowser(t, func(next http.Handler) http.Handler {
		return withoutComposerNavigationStream(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/cancellation") {
				cancellationWrites.Add(1)
			}
			next.ServeHTTP(w, r)
		}))
	})
	b, w := fixture.browser, fixture.browser.taskWorkflow
	cancelWorkflowFixtureTask(t, fixture)
	b.refreshTaskDetail()
	waitBrowser(t, fixture.callbacks, func() bool {
		return !w.cancellation.Hidden && strings.Contains(w.cancellation.Text, "No longer needed")
	})
	if !strings.Contains(strings.ToLower(w.cancellation.Text), "false") && !strings.Contains(strings.ToLower(w.cancellation.Text), "not confirmed") {
		t.Fatal("cancellation report implied the executor had stopped")
	}
	if cancellationWrites.Load() != 0 {
		t.Fatal("human report viewing sent an agent cancellation request")
	}
	b.selectTask(fixture.second.ID)
	waitBrowser(t, fixture.callbacks, func() bool { return b.selectedTaskDetail != nil && b.selectedTaskDetail.Task.ID == fixture.second.ID })
	if !w.cancellation.Hidden {
		t.Fatal("cancellation report leaked into another task")
	}
}

func TestBrowserUnknownWorkflowRemainsRecoverableAfterAnotherMutationRefresh(t *testing.T) {
	gate := newCommittedTaskResponse(t, http.MethodPatch, "")
	fixture := startEditorBrowser(t, func(next http.Handler) http.Handler {
		next = withoutComposerNavigationStream(next)
		return gate.wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPatch {
				result := httptest.NewRecorder()
				next.ServeHTTP(result, r)
				http.Error(w, "fixture lost acknowledgement", 503)
				return
			}
			next.ServeHTTP(w, r)
		}))
	})
	gate.path = "/v1/projects/demo/tasks/" + fixture.first.ID
	b, w := fixture.browser, fixture.browser.taskWorkflow
	fynetest.Tap(w.close)
	gate.await(t)
	// A separate comment acknowledgement advances the detail read generation,
	// while the status writer still awaits its lost acknowledgement.
	b.taskComposer.commentEntry.SetText("Independent comment while the status reply is pending")
	fynetest.Tap(b.taskComposer.commentSubmit)
	waitBrowser(t, fixture.callbacks, func() bool {
		return b.taskComposer.commentStatus.Text == "Comment posted." && !b.detailLoading && b.selectedTaskDetail != nil && b.selectedTaskDetail.Task.Status == "todo"
	})
	gate.unblock()
	waitBrowser(t, fixture.callbacks, func() bool { return !w.currentDraft().inFlight && w.currentDraft().unknown })
	if w.refresh.Hidden || w.refresh.Disabled() || !strings.Contains(w.status.Text, "unknown") {
		t.Fatal("another mutation refresh hid the unknown writer outcome and its recovery action")
	}
}

func TestBrowserCancellationReportRetriesAfterAnExplicitRefresh(t *testing.T) {
	var reads atomic.Int32
	fixture := startEditorBrowser(t, func(next http.Handler) http.Handler {
		return withoutComposerNavigationStream(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/cancellation") && reads.Add(1) == 1 {
				http.Error(w, "fixture temporarily offline", 503)
				return
			}
			next.ServeHTTP(w, r)
		}))
	})
	b, w := fixture.browser, fixture.browser.taskWorkflow
	cancelWorkflowFixtureTask(t, fixture)
	b.refreshTaskDetail()
	waitBrowser(t, fixture.callbacks, func() bool { return !w.cancelLoading && strings.Contains(w.cancellation.Text, "unavailable") })
	b.refreshTaskDetail()
	waitBrowser(t, fixture.callbacks, func() bool { return !b.detailLoading && !w.cancelLoading })
	if reads.Load() < 2 || !strings.Contains(w.cancellation.Text, "No longer needed") {
		t.Fatal("a transient report failure became permanent after refresh")
	}
}

func TestBrowserCreateReceiptRefreshesAfterAnotherWorkflowAction(t *testing.T) {
	arrived, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	fixture := startEditorBrowser(t, func(next http.Handler) http.Handler {
		next = withoutComposerNavigationStream(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && r.URL.Path == "/v1/projects/demo/tasks" {
				close(arrived)
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	})
	b, c, w := fixture.browser, fixture.browser.taskComposer, fixture.browser.taskWorkflow
	c.createTitle.SetText("A new task committed after another workflow action")
	fynetest.Tap(c.createSubmit)
	select {
	case <-arrived:
	case <-time.After(5 * time.Second):
		t.Fatal("create request did not arrive")
	}
	fynetest.Tap(w.close)
	waitBrowser(t, fixture.callbacks, func() bool {
		if b.selectedTaskDetail == nil || b.selectedTaskDetail.Task.Status != "done" || activeTaskListLoading(b) {
			return false
		}
		for _, row := range b.taskItems {
			if row.ID == fixture.first.ID {
				return row.Status == "done"
			}
		}
		return false
	})
	unblock()
	waitBrowser(t, fixture.callbacks, func() bool { return c.createDraft("demo").state == taskCreateAccepted && !activeTaskListLoading(b) })
	if !taskExists(b.taskItems, c.createDraft("demo").createdTaskID) || b.selectedTask != fixture.first.ID {
		t.Fatal("an unrelated workflow refresh hid the accepted create or changed selection")
	}
}

func TestBrowserDisplaysRequestedReviewWithoutReplacingLocalDraft(t *testing.T) {
	fixture := startEditorBrowser(t, withoutComposerNavigationStream)
	b, w := fixture.browser, fixture.browser.taskWorkflow
	w.reviewAction.SetText("A separate unsent local review draft")
	reason := "Review the proposed file deletion before returning this task to the queue."
	if _, err := fixture.store.UpdateTaskWorkflow(context.Background(), "demo", fixture.first.ID, storage.TaskWorkflowUpdate{Status: "user_review", ReviewAction: &reason, Policy: storage.TaskTransitionPolicy{HumanRequest: true}}, nil); err != nil {
		t.Fatal(err)
	}
	b.refreshTaskDetail()
	waitBrowser(t, fixture.callbacks, func() bool { return b.selectedTaskDetail.Task.Status == "user_review" && !w.reviewPrompt.Hidden })
	if !strings.Contains(w.reviewPrompt.Text, reason) || w.reviewAction.Text != "A separate unsent local review draft" {
		t.Fatal("requested review was hidden or replaced a local draft")
	}
	fynetest.Tap(w.resume)
	waitBrowser(t, fixture.callbacks, func() bool { return b.selectedTaskDetail.Task.Status == "todo" })
	if !w.reviewPrompt.Hidden || w.reviewAction.Text != "A separate unsent local review draft" {
		t.Fatal("resolved review leaked into the queue or lost the local draft")
	}
}

func TestBrowserOpensProjectParentWithoutFollowingUpstream(t *testing.T) {
	fixture := startEditorBrowser(t, withoutComposerNavigationStream)
	b := fixture.browser
	ctx := context.Background()
	if err := fixture.store.InsertProject(ctx, storage.Project{Ident: "sre", ChannelName: "sre", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	root, err := fixture.store.InsertTask(ctx, storage.TaskInsert{Project: "sre", Title: "Fleet rollout", Reporter: "fixture"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	project := "demo"
	parent, err := fixture.store.CreateTaskSubtask(ctx, storage.TaskSubtaskInsert{
		ParentProject: "sre", ParentID: root.ID, TargetProject: &project, Title: "Project rollout", Reporter: "fixture",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	child, err := fixture.store.InsertTask(ctx, storage.TaskInsert{
		Project: project, ParentID: &parent.ID, Title: "Project validation", Reporter: "fixture",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	b.selectTask(child.ID)
	waitBrowser(t, fixture.callbacks, func() bool { return len(b.taskParent.Objects) == 1 })
	button := b.taskParent.Objects[0].(*widget.Button)
	if button.Text != "Parent · Project rollout" {
		t.Fatalf("unexpected parent action %q", button.Text)
	}
	fynetest.Tap(button)
	waitBrowser(t, fixture.callbacks, func() bool {
		return b.selectedTaskDetail != nil && b.selectedTaskDetail.Task.ID == parent.ID
	})
	if b.selectedProject != project || b.taskTitle.Text != parent.Title {
		t.Fatalf("opening parent selected %s/%s", b.selectedProject, b.taskTitle.Text)
	}
	if label, ok := b.taskParent.Objects[0].(*widget.Label); !ok || label.Text != "Upstream parent (sre) · Fleet rollout" {
		t.Fatalf("expected upstream task shown as context, got %v", b.taskParent.Objects)
	}
	b.setMainView("Board")
	lane := b.taskBoard.lanes[0]
	waitBrowser(t, fixture.callbacks, func() bool { return taskExists(lane.items, parent.ID) })
	for i, row := range lane.items {
		if row.ID == parent.ID {
			lane.list.Select(i)
			break
		}
	}
	waitBrowser(t, fixture.callbacks, func() bool {
		return b.mainView == "Tasks" && b.selectedTaskDetail != nil && b.selectedTaskDetail.Task.ID == parent.ID
	})
	if b.selectedProject != project {
		t.Fatalf("board card changed project to %q", b.selectedProject)
	}
}

func TestBrowserBoardMovesSubtaskAndOpensItsDetails(t *testing.T) {
	fixture := startEditorBrowser(t, withoutComposerNavigationStream)
	b := fixture.browser
	ctx := context.Background()
	child, err := fixture.store.InsertTask(ctx, storage.TaskInsert{
		Project: "demo", Title: "Review first task", ParentID: &fixture.first.ID, Reporter: "fixture",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	b.refreshTaskDetail()
	waitBrowser(t, fixture.callbacks, func() bool {
		objects := b.taskSubtasks.Objects
		return len(objects) == 2 && objects[1].(*widget.Button).Text == "Review first task · Queued" &&
			strings.Contains(b.taskMeta.Text, " · general")
	})
	window := fynetest.NewWindow(b.Content())
	defer window.Close()
	window.Resize(fyne.NewSize(1280, 820))
	captureHUDState(t, "task-hierarchy", window.Canvas())
	hasChild := func(lane *taskBoardLane) bool {
		for _, task := range lane.items {
			if task.ID == child.ID && task.Parent != nil && task.Parent.ID == fixture.first.ID {
				return true
			}
		}
		return false
	}
	b.setMainView("Board")
	waitBrowser(t, fixture.callbacks, func() bool { return hasChild(b.taskBoard.lanes[0]) })
	actor := &agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "codex", OS: "linux"}
	if _, err := fixture.store.ApplyTaskTransition(ctx, "demo", child.ID, "in_progress", actor, storage.TaskTransitionPolicy{}); err != nil {
		t.Fatal(err)
	}
	b.taskBoard.refresh()
	waitBrowser(t, fixture.callbacks, func() bool {
		active := b.taskBoard.lanes[0].items
		return len(active) > 1 && active[0].ID == child.ID &&
			active[0].Status == "in_progress" && active[1].Status == "todo"
	})
	reason := "Check the Board lane for parked work."
	if _, err := fixture.store.UpdateTaskWorkflow(ctx, "demo", child.ID, storage.TaskWorkflowUpdate{
		Status: "user_review", ReviewAction: &reason, Policy: storage.TaskTransitionPolicy{HumanRequest: true},
	}, nil); err != nil {
		t.Fatal(err)
	}
	b.taskBoard.refresh()
	waitBrowser(t, fixture.callbacks, func() bool {
		return len(b.taskBoard.lanes) == 3 && !hasChild(b.taskBoard.lanes[0]) && hasChild(b.taskBoard.lanes[1])
	})
	b.taskBoard.lanes[1].list.Select(0)
	waitBrowser(t, fixture.callbacks, func() bool {
		return b.mainView == "Tasks" && b.selectedTaskDetail != nil && b.selectedTaskDetail.Task.ID == child.ID
	})
}

func TestBrowserStartsInChatAndRestoresConversationSelection(t *testing.T) {
	fixture := startEditorBrowser(t, withoutComposerNavigationStream)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	chat := registeredDesktopConversation(t, fixture.store, "demo")
	prefsPath := filepath.Join(t.TempDir(), "navigation.json")
	prefs := NavigationPreferences{
		Favorites: map[string]bool{},
		Selections: map[string]NavigationSelection{fixture.browser.endpoint: {
			Project: "demo", Conversation: chat.ID, Status: browserStatusActive, MainView: "Tasks",
		}},
	}
	if err := SaveNavigationPreferences(prefsPath, prefs); err != nil {
		t.Fatal(err)
	}
	callbacks := newUICallbacks()
	b, err := NewBrowser(BrowserConfig{Client: fixture.browser.client, PreferencesPath: prefsPath, Dispatch: callbacks.dispatch})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { b.Close(); b.Wait(); callbacks.pump() }()
	b.Start(ctx)
	waitBrowser(t, callbacks, func() bool {
		return b.mainView == "Chat" && b.selection.ProjectConversation == chat.ID &&
			len(b.standaloneChatHost.Objects) == 1 && b.prefs.Selections[workspaceSelectionKey(b.prefKey, b.activeWorkspaceID)].ProjectConversation == chat.ID
	})
}

func TestTaskBoardCardDragMovesTaskAcrossLanes(t *testing.T) {
	fixture := startEditorBrowser(t, withoutComposerNavigationStream)
	b := fixture.browser
	window := fynetest.NewWindow(b.Content())
	defer window.Close()
	window.Resize(fyne.NewSize(1280, 820))
	b.setMainView("Board")
	waitBrowser(t, fixture.callbacks, func() bool { return len(b.taskBoard.lanes[0].items) > 0 })
	target := b.taskBoard.lanes[2].list
	pos := fyne.CurrentApp().Driver().AbsolutePositionForObject(target)
	size := target.Size()
	dropAt := fyne.NewPos(pos.X+size.Width/2, pos.Y+size.Height/2)
	card := newTaskBoardCard(b.taskBoard)
	card.task = storage.TaskSummary{ID: fixture.first.ID, Status: "todo"}
	card.Dragged(&fyne.DragEvent{PointEvent: fyne.PointEvent{AbsolutePosition: dropAt}})
	card.DragEnd()
	waitBrowser(t, fixture.callbacks, func() bool {
		rows, err := fixture.store.Tasks(context.Background(), "demo", []string{"done"}, false)
		if err != nil {
			return false
		}
		for _, row := range rows {
			if row.ID == fixture.first.ID {
				return true
			}
		}
		return false
	})
}

func TestTaskBoardCardCanReorderWithinUserReview(t *testing.T) {
	fixture := startEditorBrowser(t, withoutComposerNavigationStream)
	b := fixture.browser
	ctx := context.Background()
	action := "Review this result."
	for _, id := range []string{fixture.first.ID, fixture.second.ID} {
		if _, err := fixture.store.UpdateTaskWorkflow(ctx, "demo", id, storage.TaskWorkflowUpdate{
			Status: "user_review", ReviewAction: &action, Policy: storage.TaskTransitionPolicy{HumanRequest: true},
		}, nil); err != nil {
			t.Fatal(err)
		}
	}
	window := fynetest.NewWindow(b.Content())
	defer window.Close()
	window.Resize(fyne.NewSize(1280, 820))
	b.setMainView("Board")
	waitBrowser(t, fixture.callbacks, func() bool {
		return len(b.taskBoard.lanes[1].items) == 2 && b.taskBoard.lanes[1].cards[fixture.first.ID] != nil
	})
	target := b.taskBoard.lanes[1].cards[fixture.first.ID]
	pos := fyne.CurrentApp().Driver().AbsolutePositionForObject(target)
	dropAt := fyne.NewPos(pos.X+target.Size().Width/2, pos.Y+1)
	card := newTaskBoardCard(b.taskBoard)
	card.task = storage.TaskSummary{ID: fixture.second.ID, Status: "user_review"}
	// The periodic navigation refresh may have a board read in flight at any
	// time; force that overlap so the drop is always exercised against it.
	b.taskBoard.refresh()
	if !b.taskBoard.loading {
		t.Fatal("board refresh did not start")
	}
	card.Dragged(&fyne.DragEvent{PointEvent: fyne.PointEvent{AbsolutePosition: dropAt}})
	card.DragEnd()
	waitBrowser(t, fixture.callbacks, func() bool {
		rows, err := fixture.store.Tasks(ctx, "demo", []string{"user_review"}, false)
		return err == nil && len(rows) == 2 && rows[0].ID == fixture.second.ID &&
			len(b.taskBoard.lanes[1].items) == 2 && b.taskBoard.lanes[1].items[0].ID == fixture.second.ID
	})
}

func TestTaskBoardShowsDoneReorderFromAcknowledgement(t *testing.T) {
	fixture := startEditorBrowser(t, withoutComposerNavigationStream)
	ctx := context.Background()
	board := fixture.browser.taskBoard
	window := fynetest.NewWindow(fixture.browser.Content())
	defer window.Close()
	window.Resize(fyne.NewSize(1280, 820))
	fixture.browser.setMainView("Board")
	waitBrowser(t, fixture.callbacks, func() bool { return !board.loading && len(board.lanes[0].items) > 0 })
	for _, id := range []string{fixture.first.ID, fixture.second.ID} {
		if _, err := fixture.store.UpdateTaskWorkflow(ctx, "demo", id, storage.TaskWorkflowUpdate{
			Status: "done", Policy: storage.TaskTransitionPolicy{HumanRequest: true},
		}, nil); err != nil {
			t.Fatal(err)
		}
	}
	items, err := fixture.store.Tasks(ctx, "demo", browserTaskStatuses(browserStatusAll), false)
	if err != nil {
		t.Fatal(err)
	}
	board.setItems(items)
	waitBrowser(t, fixture.callbacks, func() bool { return board.lanes[2].cards[fixture.first.ID] != nil })
	target := board.lanes[2].cards[fixture.first.ID]
	pos := fyne.CurrentApp().Driver().AbsolutePositionForObject(target)
	dropAt := fyne.NewPos(pos.X+target.Size().Width/2, pos.Y+1)
	card := newTaskBoardCard(board)
	card.task = storage.TaskSummary{ID: fixture.second.ID, Status: "done"}
	card.Dragged(&fyne.DragEvent{PointEvent: fyne.PointEvent{AbsolutePosition: dropAt}})
	card.DragEnd()
	waitBrowser(t, fixture.callbacks, func() bool {
		return len(board.lanes[2].items) == 2 && board.lanes[2].items[0].ID == fixture.second.ID && board.lanes[2].items[1].ID == fixture.first.ID
	})
}

func TestBrowserReviewNoticeRecoversWithoutNavigationEventAndDoesNotRepeat(t *testing.T) {
	fixture := startEditorBrowser(t, withoutComposerNavigationStream)
	b := fixture.browser
	waitBrowser(t, fixture.callbacks, func() bool {
		_, initialized := b.reviewNoticeCursors["demo"]
		return initialized
	})
	action := "Review and accept this result."
	if _, err := fixture.store.UpdateTaskWorkflow(context.Background(), "demo", fixture.first.ID, storage.TaskWorkflowUpdate{
		Status: "user_review", ReviewAction: &action, Policy: storage.TaskTransitionPolicy{HumanRequest: true},
	}, nil); err != nil {
		t.Fatal(err)
	}
	refresh := func() {
		b.refreshReviewNotices("demo")
		waitBrowser(t, fixture.callbacks, func() bool { return !b.reviewNoticesLoading })
	}
	fynetest.AssertNotificationSent(t, fyne.NewNotification("Task ready for review", "demo · First"), refresh)
	fynetest.AssertNotificationSent(t, nil, refresh)
	b.refreshTaskDetail()
	waitBrowser(t, fixture.callbacks, func() bool {
		return b.selectedTaskDetail.Task.Status == "user_review"
	})
	fynetest.Tap(b.taskWorkflow.close)
	waitBrowser(t, fixture.callbacks, func() bool {
		return b.selectedTaskDetail.Task.Status == "done"
	})
}

func TestBrowserWorkflowLayout(t *testing.T) {
	fixture := startEditorBrowser(t, withoutComposerNavigationStream)
	b := fixture.browser
	b.setMainView("Tasks")
	reason := "Review the proposed file deletion before returning this task to the queue."
	if _, err := fixture.store.UpdateTaskWorkflow(context.Background(), "demo", fixture.first.ID, storage.TaskWorkflowUpdate{Status: "user_review", ReviewAction: &reason, Policy: storage.TaskTransitionPolicy{HumanRequest: true}}, nil); err != nil {
		t.Fatal(err)
	}
	b.refreshTaskDetail()
	waitBrowser(t, fixture.callbacks, func() bool { return b.selectedTaskDetail.Task.Status == "user_review" })
	b.refreshTasks()
	waitBrowser(t, fixture.callbacks, func() bool {
		for _, task := range b.visibleTasks {
			if task.ID == fixture.first.ID {
				return task.Status == "user_review"
			}
		}
		return false
	})
	window := fynetest.NewWindow(b.Content())
	defer window.Close()
	window.Resize(fyne.NewSize(1280, 820))
	b.Content().Refresh()
	captureHUDState(t, "user-review", window.Canvas())
	if err := writeHUDPNG(window.Canvas(), filepath.Join(t.TempDir(), "amux-task-workflow-preview.png")); err != nil {
		t.Fatal(err)
	}
}

func TestBrowserWorkflowReceiptCannotRetargetAnotherProject(t *testing.T) {
	gate := newCommittedTaskResponse(t, http.MethodPatch, "")
	fixture := startEditorBrowser(t, func(h http.Handler) http.Handler { return gate.wrap(withoutComposerNavigationStream(h)) })
	b, w := fixture.browser, fixture.browser.taskWorkflow
	gate.path = "/v1/projects/demo/tasks/" + fixture.first.ID
	if err := fixture.store.InsertProject(context.Background(), storage.Project{Ident: "beta", ChannelName: "beta", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	other, err := fixture.store.InsertTask(context.Background(), storage.TaskInsert{Project: "beta", Title: "Another project", Reporter: "user"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	fynetest.Tap(w.close)
	gate.await(t)
	b.selectProject("beta")
	waitBrowser(t, fixture.callbacks, func() bool { return len(b.taskItems) == 1 })
	b.selectTask(other.ID)
	waitBrowser(t, fixture.callbacks, func() bool { return b.selectedTaskDetail != nil && b.selectedTaskDetail.Task.ID == other.ID })
	w.reviewAction.SetText("Unsent beta decision")
	gate.unblock()
	waitBrowser(t, fixture.callbacks, func() bool { return !w.drafts[taskEditorKey("demo", fixture.first.ID)].inFlight })
	if b.selectedProject != "beta" || b.selectedTask != other.ID || b.selectedTaskDetail.Task.Status != "todo" || w.reviewAction.Text != "Unsent beta decision" {
		t.Fatal("late workflow acknowledgement retargeted another project")
	}
}

func TestNewBrowserWithoutUserConfigKeepsExplicitNavigationAndShowsWorkSettingsError(t *testing.T) {
	t.Setenv("HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("APPDATA", "")
	t.Setenv("AMUX_WORK_SUBMISSION_PREFERENCES", "")

	fixture := newWorkSettingsBrowser(t, "", true)
	panel := fixture.browser.workSubmissionSettings
	if fixture.browser.prefsPath != fixture.navigationPath {
		t.Fatalf("explicit navigation path lost: got %q want %q", fixture.browser.prefsPath, fixture.navigationPath)
	}
	if panel.status.Text == "" || !strings.Contains(panel.status.Text, "Could not load work submission preferences") {
		t.Fatalf("missing visible work preferences error: %q (path %q)", panel.status.Text, panel.path)
	}
	if panel.accordion == nil || len(panel.accordion.Items) != 1 {
		t.Fatal("work submission settings are not available in the Browser")
	}
	panel.accordion.Open(0)
	if !panel.accordion.Items[0].Open {
		t.Fatal("settings error is not visible because its section did not open")
	}
}

func TestBrowserWorkSettingsDraftSurvivesNavigationAndCancelDoesNotWrite(t *testing.T) {
	initial := []byte(`{"work_submission":{"mode":"commit_and_push","branch_prefix":"amux/"},"unrelated":{"keep":true}}`)
	workPath := filepath.Join(t.TempDir(), "work-preferences.json")
	if err := os.WriteFile(workPath, initial, 0o600); err != nil {
		t.Fatal(err)
	}
	fixture := newWorkSettingsBrowser(t, workPath, false)
	b, p := fixture.browser, fixture.browser.workSubmissionSettings
	composer, editor := b.taskComposer, b.taskEditor

	composer.createTitle.SetText("Unsaved task composer draft")
	composer.commentEntry.SetText("Unsaved comment draft")
	editor.titleEntry.SetText("Unsaved editor draft")
	initialWorkerSelection := b.prefs.WorkerPools[b.endpoint]
	if initialWorkerSelection != "saved-pool" {
		t.Fatalf("fixture worker selection missing: %q", initialWorkerSelection)
	}

	p.mode.SetSelected("Pull request")
	p.prefix.SetText("  review/ ")
	p.accordion.Close(0)
	if p.accordion.Items[0].Open {
		t.Fatal("settings accordion did not close")
	}
	p.accordion.Open(0)
	if !p.accordion.Items[0].Open || p.draft.Mode != "pull_request" || p.draft.BranchPrefix != "  review/ " {
		t.Fatalf("settings draft changed while closing/opening accordion: %+v", p.draft)
	}
	if composer.createTitle.Text != "Unsaved task composer draft" || composer.commentEntry.Text != "Unsaved comment draft" || editor.titleEntry.Text != "Unsaved editor draft" {
		t.Fatal("opening settings changed task composer or editor drafts")
	}

	b.selectTask(fixture.second.ID)
	waitBrowser(t, fixture.callbacks, func() bool {
		return b.selectedTask == fixture.second.ID && b.selectedTaskDetail != nil && b.selectedTaskDetail.Task.ID == fixture.second.ID
	})
	if p.draft.Mode != "pull_request" || p.draft.BranchPrefix != "  review/ " || composer.createTitle.Text != "Unsaved task composer draft" {
		t.Fatal("task navigation changed work settings or project-level composer draft")
	}
	b.selectTask(fixture.first.ID)
	waitBrowser(t, fixture.callbacks, func() bool {
		return b.selectedTask == fixture.first.ID && b.selectedTaskDetail != nil && b.selectedTaskDetail.Task.ID == fixture.first.ID
	})
	if editor.titleEntry.Text != "Unsaved editor draft" || composer.commentEntry.Text != "Unsaved comment draft" {
		t.Fatal("task navigation discarded the task-scoped editor or comment draft")
	}

	b.selectProject("beta")
	waitBrowser(t, fixture.callbacks, func() bool { return b.selectedProject == "beta" && !activeTaskListLoading(b) })
	if p.draft.Mode != "pull_request" || p.draft.BranchPrefix != "  review/ " || b.prefs.WorkerPools[b.endpoint] != initialWorkerSelection {
		t.Fatal("project navigation changed work settings draft or saved worker selection")
	}
	b.selectProject("demo")
	waitBrowser(t, fixture.callbacks, func() bool { return b.selectedProject == "demo" && !activeTaskListLoading(b) })

	p.cancelDraft()
	if p.draft.Mode != "commit_and_push" || p.draft.BranchPrefix != "amux/" || p.mode.Selected != "Commit and push" || p.prefix.Text != "amux/" {
		t.Fatalf("cancel did not restore confirmed settings: draft=%+v mode=%q prefix=%q", p.draft, p.mode.Selected, p.prefix.Text)
	}
	after, err := os.ReadFile(workPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(initial) {
		t.Fatalf("cancel mutated preferences file:\nbefore %s\nafter  %s", initial, after)
	}
	first, err := fixture.store.Task(context.Background(), "demo", fixture.first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if first.Task.Title != "First" || len(first.Comments) != 0 {
		t.Fatalf("settings navigation mutated task data: %+v", first)
	}
	if b.prefs.WorkerPools[b.endpoint] != initialWorkerSelection {
		t.Fatal("settings cancel changed saved worker selection")
	}
}

type workSettingsBrowserFixture struct {
	store          *storage.Store
	first, second  *storage.Task
	browser        *Browser
	callbacks      *uiCallbacks
	navigationPath string
}

func newWorkSettingsBrowser(t *testing.T, workPath string, omitWorkPath bool) workSettingsBrowserFixture {
	t.Helper()
	app := fynetest.NewApp()
	t.Cleanup(app.Quit)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	t.Cleanup(cancel)
	store, err := openHUDDatabase(ctx, filepath.Join(t.TempDir(), "browser.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	for _, project := range []string{"demo", "beta"} {
		if err := store.InsertProject(ctx, storage.Project{Ident: project, ChannelName: project, Kind: "adhoc"}); err != nil {
			t.Fatal(err)
		}
	}
	first, err := store.InsertTask(ctx, storage.TaskInsert{Project: "demo", Title: "First", Reporter: "user"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	second, err := store.InsertTask(ctx, storage.TaskInsert{Project: "demo", Title: "Second", Reporter: "user"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.InsertTask(ctx, storage.TaskInsert{Project: "beta", Title: "Other project", Reporter: "user"}, nil); err != nil {
		t.Fatal(err)
	}
	handler, err := server.NewHandler(store, "work-settings-test-key")
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(handler)
	t.Cleanup(host.Close)
	t.Cleanup(func() { _ = handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(ctx) })
	client, err := gatewayclient.New(host.URL, "work-settings-test-key", host.Client())
	if err != nil {
		t.Fatal(err)
	}
	navigationPath := filepath.Join(t.TempDir(), "navigation.json")
	if err := SaveNavigationPreferences(navigationPath, NavigationPreferences{
		WorkerPools: map[string]string{client.Endpoint(): "saved-pool"},
	}); err != nil {
		t.Fatal(err)
	}
	callbacks := newUICallbacks()
	config := BrowserConfig{Client: client, Project: "demo", PreferencesPath: navigationPath, Dispatch: callbacks.dispatch}
	if !omitWorkPath {
		config.WorkPreferencesPath = workPath
	}
	browser, err := NewBrowser(config)
	if err != nil {
		t.Fatal(err)
	}
	window := app.NewWindow("Work submission settings fixture")
	window.SetContent(browser.Content())
	window.Resize(fyne.NewSize(1280, 820))
	window.Show()
	t.Cleanup(window.Close)
	t.Cleanup(func() { browser.Close(); browser.Wait(); callbacks.pump() })
	browser.Start(ctx)
	waitBrowser(t, callbacks, func() bool { return len(browser.taskItems) == 2 && browser.selectedProject == "demo" })
	browser.selectTask(first.ID)
	waitBrowser(t, callbacks, func() bool {
		return browser.selectedTaskDetail != nil && browser.selectedTaskDetail.Task.ID == first.ID
	})
	return workSettingsBrowserFixture{store: store, first: first, second: second, browser: browser, callbacks: callbacks, navigationPath: navigationPath}
}

func TestProjectConversationResponseCannotCrossProjectSelection(t *testing.T) {
	app := fynetest.NewApp()
	t.Cleanup(app.Quit)
	alphaStarted, releaseAlpha := make(chan struct{}), make(chan struct{})
	var release sync.Once
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/projects/alpha/conversations":
			close(alphaStarted)
			select {
			case <-releaseAlpha:
			case <-r.Context().Done():
				return
			}
			_ = json.NewEncoder(w).Encode([]storage.Conversation{{ID: "alpha-chat", ProjectIdent: "alpha"}})
		case "/v1/projects/beta/conversations":
			_ = json.NewEncoder(w).Encode([]storage.Conversation{{ID: "beta-chat", ProjectIdent: "beta"}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(func() {
		release.Do(func() { close(releaseAlpha) })
		host.Close()
	})
	client, err := gatewayclient.New(host.URL, "fixture-key", host.Client())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	callbacks := make(chan func(), 2)
	browser := &Browser{
		ctx: ctx, client: client, selectedProject: "alpha",
		dispatch: func(fn func()) {
			select {
			case callbacks <- fn:
			case <-ctx.Done():
			}
		},
		projectConversationList: widget.NewList(func() int { return 0 }, func() fyne.CanvasObject { return widget.NewLabel("") }, func(widget.ListItemID, fyne.CanvasObject) {}),
	}
	t.Cleanup(func() {
		cancel()
		release.Do(func() { close(releaseAlpha) })
		browser.wg.Wait()
	})
	browser.loadProjectConversations()
	select {
	case <-alphaStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("alpha conversation request did not start")
	}
	browser.selectedProject = "beta"
	browser.loadProjectConversations()
	next := func(label string) {
		t.Helper()
		select {
		case callback := <-callbacks:
			callback()
		case <-time.After(3 * time.Second):
			t.Fatalf("%s response was not dispatched", label)
		}
	}
	next("beta")
	if browser.projectConversationsLoading || len(browser.projectConversationItems) != 1 || browser.projectConversationItems[0].ID != "beta-chat" {
		t.Fatalf("beta response = %+v loading=%v", browser.projectConversationItems, browser.projectConversationsLoading)
	}
	release.Do(func() { close(releaseAlpha) })
	next("stale alpha")
	if browser.selectedProject != "beta" || browser.projectConversationsLoading || len(browser.projectConversationItems) != 1 || browser.projectConversationItems[0].ID != "beta-chat" || browser.projectConversationItems[0].ProjectIdent != "beta" {
		t.Fatalf("stale alpha changed beta view: project=%q conversations=%+v loading=%v", browser.selectedProject, browser.projectConversationItems, browser.projectConversationsLoading)
	}
}

type heldTaskListResponse struct {
	entered chan struct{}
	release chan struct{}
	active  atomic.Bool
	once    sync.Once
}

func (g *heldTaskListResponse) unblock() { g.once.Do(func() { close(g.release) }) }

func (g *heldTaskListResponse) hasEntered() bool {
	select {
	case <-g.entered:
		return true
	default:
		return false
	}
}

func (g *heldTaskListResponse) wrap(next http.Handler) http.Handler {
	var held atomic.Bool
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !strings.HasPrefix(r.URL.Path, "/v1/projects/") || !strings.HasSuffix(r.URL.Path, "/tasks") || !g.active.Load() || !held.CompareAndSwap(false, true) {
			next.ServeHTTP(w, r)
			return
		}
		result := httptest.NewRecorder()
		next.ServeHTTP(result, r)
		close(g.entered)
		select {
		case <-g.release:
		case <-r.Context().Done():
			return
		}
		for key, values := range result.Header() {
			w.Header()[key] = values
		}
		w.WriteHeader(result.Code)
		_, _ = w.Write(result.Body.Bytes())
	})
}

func TestBrowserTaskListResponseStaysWithOriginWorkspace(t *testing.T) {
	gate := &heldTaskListResponse{entered: make(chan struct{}), release: make(chan struct{})}
	fixture := startEditorBrowser(t, gate.wrap)
	t.Cleanup(gate.unblock)
	b := fixture.browser
	if err := fixture.store.InsertProject(t.Context(), storage.Project{Ident: "beta", ChannelName: "beta", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	b.Refresh()
	waitBrowser(t, fixture.callbacks, func() bool { return projectExists(b.projectItems, "beta") })
	origin := b.activeWorkspaceID
	gate.active.Store(true)
	b.refreshTasks()
	waitBrowser(t, fixture.callbacks, gate.hasEntered)
	fynetest.Tap(b.workspaceAdd)
	peer := b.activeWorkspaceID
	for i, project := range b.visibleProjects {
		if project.Ident == "beta" {
			b.projects.Select(i)
			break
		}
	}
	if b.selectedProject != "beta" {
		t.Fatalf("peer workspace did not bind beta: %q", b.selectedProject)
	}
	gate.unblock()
	waitBrowser(t, fixture.callbacks, func() bool {
		state := b.taskLists[origin]
		return state != nil && !state.loading && len(state.items) == 2
	})
	activeContainsOriginTask := false
	for _, task := range b.taskItems {
		activeContainsOriginTask = activeContainsOriginTask || task.Title == "First"
	}
	if b.activeWorkspaceID != peer || b.selectedProject != "beta" || activeContainsOriginTask {
		t.Fatalf("origin list response changed the active workspace: workspace=%q project=%q tasks=%+v", b.activeWorkspaceID, b.selectedProject, b.taskItems)
	}
	if got := b.taskLists[origin].items[0].Title; got != "First" {
		t.Fatalf("origin workspace did not retain its response: title=%q", got)
	}
	selectWorkspaceID(t, b, origin)
	if b.selectedProject != "demo" || len(b.taskItems) != 2 || b.taskItems[0].Title != "First" {
		t.Fatalf("origin workspace did not restore its task list snapshot: project=%q tasks=%+v", b.selectedProject, b.taskItems)
	}
}

func TestBrowserTaskListResponseIsRejectedAfterWorkspaceRebind(t *testing.T) {
	gate := &heldTaskListResponse{entered: make(chan struct{}), release: make(chan struct{})}
	fixture := startEditorBrowser(t, gate.wrap)
	t.Cleanup(gate.unblock)
	b := fixture.browser
	if err := fixture.store.InsertProject(t.Context(), storage.Project{Ident: "beta", ChannelName: "beta", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	b.Refresh()
	waitBrowser(t, fixture.callbacks, func() bool { return projectExists(b.projectItems, "beta") })
	workspace := b.activeWorkspaceID
	gate.active.Store(true)
	b.refreshTasks()
	waitBrowser(t, fixture.callbacks, gate.hasEntered)
	for i, project := range b.visibleProjects {
		if project.Ident == "beta" {
			b.projects.Select(i)
			break
		}
	}
	state := b.taskLists[workspace]
	if b.selectedProject != "beta" || state.project != "beta" || !state.loading {
		t.Fatalf("new project list query was not established: selected=%q state=%+v", b.selectedProject, state)
	}
	gate.unblock()
	waitBrowser(t, fixture.callbacks, func() bool { return !state.loading })
	containsOldTask := false
	for _, task := range state.items {
		containsOldTask = containsOldTask || task.Title == "First"
	}
	if containsOldTask || b.selectedProject != "beta" || len(b.taskItems) != 0 {
		t.Fatalf("old project response overrode the rebound workspace: selected=%q state=%+v", b.selectedProject, state)
	}
}

type taskSearchResponseFixture struct {
	active atomic.Bool
	mu     sync.Mutex
	reads  [][]string
	rows   []storage.TaskSummary
}

func (f *taskSearchResponseFixture) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !f.active.Load() || r.Method != http.MethodGet || !strings.HasPrefix(r.URL.Path, "/v1/projects/") || !strings.HasSuffix(r.URL.Path, "/tasks") {
			next.ServeHTTP(w, r)
			return
		}
		statuses := strings.Split(r.URL.Query().Get("status"), ",")
		f.mu.Lock()
		f.reads = append(f.reads, append([]string(nil), statuses...))
		f.mu.Unlock()
		allowed := make(map[string]bool, len(statuses))
		for _, status := range statuses {
			allowed[status] = true
		}
		rows := make([]storage.TaskSummary, 0, len(f.rows))
		for _, row := range f.rows {
			if allowed[row.Status] {
				rows = append(rows, row)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(rows)
	})
}

func (f *taskSearchResponseFixture) requestStatuses() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	result := make([][]string, len(f.reads))
	for i := range f.reads {
		result[i] = append([]string(nil), f.reads[i]...)
	}
	return result
}

func TestBrowserTaskSearchCrossesStatusesWithoutChangingStatusFilter(t *testing.T) {
	search := &taskSearchResponseFixture{rows: []storage.TaskSummary{
		{ID: "01a16c87-1234-4567-890a-123456789abc", Title: "Windows integration check", Status: "user_review", Labels: []string{"os:windows"}},
		{ID: "task-linux", Title: "Linux terminal", Status: "todo"},
		{ID: "task-done", Title: "Windows check complete", Status: "done", Labels: []string{"bug"}},
	}}
	fixture := startEditorBrowser(t, search.wrap)
	b := fixture.browser
	allStatuses := []string{"todo", "in_progress", "stalled", "user_review", "done", "cancelled"}
	originalTasks, err := fixture.store.Tasks(context.Background(), "demo", allStatuses, false)
	if err != nil {
		t.Fatal(err)
	}
	b.statusSelect.SetSelected("Queued")
	waitBrowser(t, fixture.callbacks, func() bool {
		state := b.taskLists[b.activeWorkspaceID]
		return state != nil && !state.loading && state.status == "todo" && !state.allStates
	})
	search.active.Store(true)

	b.taskSearch.SetText(" #01A16C87 ")
	waitBrowser(t, fixture.callbacks, func() bool {
		state := b.taskLists[b.activeWorkspaceID]
		return state != nil && !state.loading && state.allStates && len(state.items) == 3 && len(b.visibleTasks) == 1
	})
	if got := b.visibleTasks[0].ID; got != "01a16c87-1234-4567-890a-123456789abc" {
		t.Fatalf("short-ID search selected %q", got)
	}
	if b.selection.Status != "todo" || b.prefs.Selections[workspaceSelectionKey(b.prefKey, b.activeWorkspaceID)].Status != "todo" {
		t.Fatal("cross-state search changed the saved status filter")
	}

	for query, want := range map[string][]string{
		"01a16c87-1234-4567-890a-123456789abc": {"01a16c87-1234-4567-890a-123456789abc"},
		"check WINDOWS":                        {"01a16c87-1234-4567-890a-123456789abc", "task-done"},
		"os:WINDOWS":                           {"01a16c87-1234-4567-890a-123456789abc"},
		"bug":                                  {"task-done"},
		"nonexistent":                          {},
	} {
		b.taskSearch.SetText(query)
		wantSet := make(map[string]bool, len(want))
		for _, id := range want {
			wantSet[id] = true
		}
		waitBrowser(t, fixture.callbacks, func() bool { return visibleTaskIDsMatch(b.visibleTasks, wantSet) })
		if b.selection.Status != "todo" || !b.taskLists[b.activeWorkspaceID].allStates {
			t.Fatalf("query %q changed the status/search scope", query)
		}
	}

	b.taskSearch.SetText("")
	waitBrowser(t, fixture.callbacks, func() bool {
		state := b.taskLists[b.activeWorkspaceID]
		return state != nil && !state.loading && !state.allStates && len(b.taskItems) == 1 && len(b.visibleTasks) == 1
	})
	if b.taskItems[0].Status != "todo" || b.selection.Status != "todo" || b.selection.TaskFilter != "" {
		t.Fatalf("blank search did not restore the selected status scope: status=%q query=%q tasks=%+v", b.selection.Status, b.selection.TaskFilter, b.taskItems)
	}
	if got := search.requestStatuses(); !reflect.DeepEqual(got, [][]string{allStatuses, {"todo"}}) {
		t.Fatalf("list request status scopes = %v, want all states then todo", got)
	}
	afterTasks, err := fixture.store.Tasks(context.Background(), "demo", allStatuses, false)
	if err != nil || !reflect.DeepEqual(afterTasks, originalTasks) {
		t.Fatalf("search changed the gateway task queue: before=%+v after=%+v err=%v", originalTasks, afterTasks, err)
	}
}

func visibleTaskIDsMatch(rows []storage.TaskSummary, expected map[string]bool) bool {
	if len(rows) != len(expected) {
		return false
	}
	for _, row := range rows {
		if !expected[row.ID] {
			return false
		}
	}
	return true
}

func TestBrowserWorkspaceAddSwitchClosePersistsProjectBinding(t *testing.T) {
	fixture := startEditorBrowser(t, func(next http.Handler) http.Handler { return next })
	b := fixture.browser
	prefsPath := filepath.Join(t.TempDir(), "navigation.json")
	b.prefsPath = prefsPath
	if err := fixture.store.InsertProject(context.Background(), storage.Project{Ident: "beta", ChannelName: "beta", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	b.Refresh()
	waitBrowser(t, fixture.callbacks, func() bool { return projectExists(b.projectItems, "beta") })

	first := b.activeWorkspaceID
	firstCheckout := filepath.Join(t.TempDir(), "demo-checkout")
	b.selection.CheckoutPath = firstCheckout
	b.persist()
	b.projectSearch.SetText("demo")
	b.statusSelect.SetSelected("Queued")
	b.taskSearch.SetText("First")
	fynetest.Tap(b.workspaceAdd)
	second := b.activeWorkspaceID
	if first == second || len(b.workspaceIDs) != 2 {
		t.Fatalf("workspace add did not allocate stable identity: ids=%v active=%q", b.workspaceIDs, second)
	}
	b.projectSearch.SetText("beta")
	for i, item := range b.visibleProjects {
		if item.Ident == "beta" {
			b.projects.Select(i)
			break
		}
	}
	b.statusSelect.SetSelected("All")
	b.taskSearch.SetText("Beta task")
	if b.selectedProject != "beta" || b.prefs.Selections[workspaceSelectionKey(b.prefKey, second)].Project != "beta" {
		t.Fatalf("project selector did not bind beta to the active workspace: selected=%q prefs=%+v", b.selectedProject, b.prefs.Selections)
	}
	secondCheckout := filepath.Join(t.TempDir(), "beta-checkout")
	b.selection.CheckoutPath = secondCheckout
	b.persist()

	selectWorkspaceID(t, b, first)
	if b.selectedProject != "demo" || b.projectSearch.Text != "demo" || b.taskSearch.Text != "First" || b.statusSelect.Selected != "Queued" || b.selection.CheckoutPath != firstCheckout {
		t.Fatalf("switch did not restore first workspace selection: project=%q project-filter=%q task-filter=%q status=%q", b.selectedProject, b.projectSearch.Text, b.taskSearch.Text, b.statusSelect.Selected)
	}
	selectWorkspaceID(t, b, second)
	if b.selectedProject != "beta" || b.projectSearch.Text != "beta" || b.taskSearch.Text != "Beta task" || b.statusSelect.Selected != "All" || b.selection.CheckoutPath != secondCheckout {
		t.Fatalf("switch did not restore second workspace selection: project=%q project-filter=%q task-filter=%q status=%q", b.selectedProject, b.projectSearch.Text, b.taskSearch.Text, b.statusSelect.Selected)
	}
	b.projectSearch.SetText("")
	for i, item := range b.visibleProjects {
		if item.Ident == "demo" {
			b.projects.Select(i)
			break
		}
	}
	if b.selection.CheckoutPath != "" || b.prefs.Selections[workspaceSelectionKey(b.prefKey, second)].CheckoutPath != "" {
		t.Fatalf("changing project retained the previous checkout binding: selection=%+v", b.selection)
	}
	if b.taskSearch.Text != "" || b.selection.TaskFilter != "" || b.selection.Status != browserStatusActive || b.statusSelect.Selected != "Active" {
		t.Fatalf("changing project did not reset task filters and Active status: search=%q selection=%+v status=%q", b.taskSearch.Text, b.selection, b.statusSelect.Selected)
	}
	fynetest.Tap(b.workspaceClose)
	if len(b.workspaceIDs) != 1 || b.workspaceIDs[0] != first || b.activeWorkspaceID != first || b.selectedProject != "demo" {
		t.Fatalf("close did not select the surviving workspace: ids=%v active=%q project=%q", b.workspaceIDs, b.activeWorkspaceID, b.selectedProject)
	}

	b.Close()
	b.Wait()
	reopened, err := NewBrowser(BrowserConfig{Client: b.client, PreferencesPath: prefsPath, Dispatch: fixture.callbacks.dispatch})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reopened.Close(); reopened.Wait() })
	if len(reopened.workspaceIDs) != 1 || reopened.activeWorkspaceID != first || reopened.selection.Project != "demo" {
		t.Fatalf("workspace state did not survive browser recreation: ids=%v active=%q selection=%+v", reopened.workspaceIDs, reopened.activeWorkspaceID, reopened.selection)
	}
}

func TestBrowserWorkspaceCloseBlocksPendingAndUnconfirmedCreate(t *testing.T) {
	t.Run("pending", func(t *testing.T) {
		gate := newCommittedTaskResponse(t, http.MethodPost, "/v1/projects/demo/tasks")
		fixture := startEditorBrowser(t, gate.wrap)
		b, c := fixture.browser, fixture.browser.taskComposer
		workspaceID := b.activeWorkspaceID
		c.createTitle.SetText("Pending task receipt")
		fynetest.Tap(c.createSubmit)
		gate.await(t)
		fynetest.Tap(b.workspaceClose)
		if !b.hasWorkspace(workspaceID) || !strings.Contains(b.browserStatus.Text, "pending") {
			t.Fatal("pending create did not block workspace close with an explanation")
		}
		gate.unblock()
		waitBrowser(t, fixture.callbacks, func() bool { return c.createDraft("demo").state == taskCreateAccepted })
	})

	t.Run("unconfirmed", func(t *testing.T) {
		fixture := startEditorBrowser(t, func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost && r.URL.Path == "/v1/projects/demo/tasks" {
					result := httptest.NewRecorder()
					next.ServeHTTP(result, r)
					http.Error(w, "acknowledgement lost", http.StatusServiceUnavailable)
					return
				}
				next.ServeHTTP(w, r)
			})
		})
		b, c := fixture.browser, fixture.browser.taskComposer
		workspaceID := b.activeWorkspaceID
		c.createTitle.SetText("Unconfirmed task receipt")
		fynetest.Tap(c.createSubmit)
		waitBrowser(t, fixture.callbacks, func() bool { return c.createDraft("demo").state == taskCreateUnknown })
		fynetest.Tap(b.workspaceClose)
		if !b.hasWorkspace(workspaceID) || !strings.Contains(b.browserStatus.Text, "unconfirmed") {
			t.Fatal("unconfirmed create did not block workspace close with an explanation")
		}
	})
}

func TestBrowserCloseInactivePeerKeepsActiveTaskDetailCallback(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	var hold atomic.Bool
	var held atomic.Bool
	const responseTitle = "Updated by the pending detail response"
	fixture := startEditorBrowser(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			isDetail := r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/projects/demo/tasks/") && !strings.HasSuffix(r.URL.Path, "/conversations")
			if !isDetail || !hold.Load() || !held.CompareAndSwap(false, true) {
				next.ServeHTTP(w, r)
				return
			}
			result := httptest.NewRecorder()
			next.ServeHTTP(result, r)
			var payload map[string]json.RawMessage
			if err := json.Unmarshal(result.Body.Bytes(), &payload); err != nil {
				http.Error(w, "invalid synthetic task response", http.StatusInternalServerError)
				return
			}
			updatedTitle, _ := json.Marshal(responseTitle)
			payload["title"] = updatedTitle
			close(entered)
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(result.Code)
			_ = json.NewEncoder(w).Encode(payload)
		})
	})
	t.Cleanup(unblock)
	b := fixture.browser
	activeWorkspace := b.activeWorkspaceID
	fynetest.Tap(b.workspaceAdd)
	peerWorkspace := b.activeWorkspaceID
	if peerWorkspace == activeWorkspace {
		t.Fatal("workspace add did not create a peer")
	}
	selectWorkspaceID(t, b, activeWorkspace)
	waitBrowser(t, fixture.callbacks, func() bool {
		return b.activeWorkspaceID == activeWorkspace && !b.detailLoading && b.selectedTaskDetail != nil && b.selectedTaskDetail.Task.ID == fixture.first.ID
	})

	hold.Store(true)
	b.refreshTaskDetail()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("active task detail request did not start")
	}
	requestGeneration := b.taskGen
	if !b.detailLoading {
		t.Fatal("active task detail request was not marked in flight")
	}
	peerLabel := ""
	for label, id := range b.workspacePeerOptionIDs {
		if id == peerWorkspace {
			peerLabel = label
			break
		}
	}
	if peerLabel == "" {
		t.Fatalf("inactive peer %q is absent from close-peer options: %v", peerWorkspace, b.workspacePeerOptionIDs)
	}
	b.workspacePeerSelect.SetSelected(peerLabel)
	if b.workspacePeerClose.Disabled() {
		t.Fatal("close-peer action did not enable for selected inactive workspace")
	}
	fynetest.Tap(b.workspacePeerClose)
	if b.activeWorkspaceID != activeWorkspace || !b.hasWorkspace(activeWorkspace) || b.hasWorkspace(peerWorkspace) || b.taskGen != requestGeneration || !b.detailLoading {
		t.Fatalf("peer close disturbed active task request: active=%q ids=%v generation=%d/%d loading=%v", b.activeWorkspaceID, b.workspaceIDs, b.taskGen, requestGeneration, b.detailLoading)
	}
	unblock()
	waitBrowser(t, fixture.callbacks, func() bool {
		return !b.detailLoading && b.selectedTaskDetail != nil && b.selectedTaskDetail.Task.Title == responseTitle
	})
	if b.activeWorkspaceID != activeWorkspace || b.selectedProject != "demo" || b.selectedTask != fixture.first.ID || b.taskTitle.Text != responseTitle || !strings.HasPrefix(b.taskMeta.Text, "Queued") {
		t.Fatalf("active detail callback did not settle after peer close: active=%q project=%q task=%q detail=%+v title=%q", b.activeWorkspaceID, b.selectedProject, b.selectedTask, b.selectedTaskDetail, b.taskTitle.Text)
	}
}

func TestBrowserLateCreateReceiptUpdatesOriginWorkspace(t *testing.T) {
	gate := newCommittedTaskResponse(t, http.MethodPost, "/v1/projects/demo/tasks")
	fixture := startEditorBrowser(t, gate.wrap)
	b, c := fixture.browser, fixture.browser.taskComposer
	if err := fixture.store.InsertProject(context.Background(), storage.Project{Ident: "beta", ChannelName: "beta", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	b.Refresh()
	waitBrowser(t, fixture.callbacks, func() bool { return projectExists(b.projectItems, "beta") })
	originWorkspace := b.activeWorkspaceID
	c.createTitle.SetText("Create in origin workspace")
	fynetest.Tap(c.createSubmit)
	gate.await(t)
	b.selectProject("beta")
	if b.activeWorkspaceID != originWorkspace || b.selectedProject != "beta" || c.receiptDraft(originWorkspace).state != taskCreatePending {
		t.Fatal("rebinding the originating workspace did not preserve its pending receipt")
	}
	fynetest.Tap(b.workspaceAdd)
	otherWorkspace := b.activeWorkspaceID
	for i, item := range b.visibleProjects {
		if item.Ident == "beta" {
			b.projects.Select(i)
			break
		}
	}
	c.createTitle.SetText("Independent beta draft")
	gate.unblock()
	originDraft := c.createDraftFor(originWorkspace, "demo")
	waitBrowser(t, fixture.callbacks, func() bool { return originDraft.state == taskCreateAccepted && !originDraft.inFlight })
	otherDraft := c.createDraftFor(otherWorkspace, "beta")
	if b.activeWorkspaceID != otherWorkspace || b.selectedProject != "beta" || otherDraft.title != "Independent beta draft" || otherDraft.state != taskCreateReady {
		t.Fatalf("late receipt retargeted the active workspace: active=%q project=%q origin=%+v other=%+v", b.activeWorkspaceID, b.selectedProject, originDraft, otherDraft)
	}
	selectWorkspaceID(t, b, originWorkspace)
	if b.selectedProject != "beta" || originDraft.createdTaskID == "" || c.receiptDraft(originWorkspace) != originDraft || !strings.Contains(c.createStatus.Text, originDraft.createdTaskID) {
		t.Fatal("origin workspace did not retain its accepted receipt")
	}
}

func TestBrowserDirectoryCallbackSurvivesClosingPeerWorkspace(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	var hold atomic.Bool
	var targetReads atomic.Int32
	target := storage.TaskMachineCapacity{Target: storage.TaskMachineTarget{MachineID: "machine", Provider: "codex"}, OS: "linux", FreeSlots: 1}
	fixture := startEditorBrowser(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet && r.URL.Path == "/v1/projects/demo/task-targets" && hold.Load() {
				targetReads.Add(1)
				select {
				case <-entered:
				default:
					close(entered)
				}
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(storage.TargetDirectory{Machines: []storage.TaskMachineCapacity{target}})
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	t.Cleanup(unblock)
	b, c := fixture.browser, fixture.browser.taskComposer
	originWorkspace := b.activeWorkspaceID
	waitBrowser(t, fixture.callbacks, func() bool {
		draft := c.createDraftFor(originWorkspace, "demo")
		assignment := b.taskAssignment.currentDraft()
		return !draft.targetsLoading && draft.targetsLoaded &&
			assignment != nil && assignment.targetsLoaded && !assignment.loading
	})
	hold.Store(true)
	c.loadRoutingTargets()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("target directory request did not start")
	}
	fynetest.Tap(b.workspaceAdd)
	peerWorkspace := b.activeWorkspaceID
	if peerWorkspace == originWorkspace {
		t.Fatal("workspace add did not switch to the peer")
	}
	fynetest.Tap(b.workspaceClose)
	if b.activeWorkspaceID != originWorkspace || !b.hasWorkspace(originWorkspace) || b.hasWorkspace(peerWorkspace) {
		t.Fatalf("closing peer did not restore surviving workspace: active=%q ids=%v", b.activeWorkspaceID, b.workspaceIDs)
	}
	if targetReads.Load() != 1 {
		t.Fatalf("switching back duplicated the pending target read: %d", targetReads.Load())
	}
	unblock()
	waitBrowser(t, fixture.callbacks, func() bool {
		draft := c.createDraftFor(originWorkspace, "demo")
		return !draft.targetsLoading && draft.targetsLoaded && len(draft.targets) == 1
	})
	if c.createDraftFor(originWorkspace, "demo").targets[0].Target != target.Target {
		t.Fatal("directory callback did not retain the exact target for the surviving workspace")
	}
}

func selectWorkspaceID(t *testing.T, b *Browser, id string) {
	t.Helper()
	for label, candidate := range b.workspaceOptionIDs {
		if candidate == id {
			b.workspaceSelect.SetSelected(label)
			if b.activeWorkspaceID != id {
				t.Fatalf("workspace selector did not activate %q", id)
			}
			return
		}
	}
	t.Fatalf("workspace %q is absent from selector options", id)
}

func triggerStatusMenuItem(t *testing.T, b *Browser, label string) {
	t.Helper()
	menu := b.statusFilterMenu()
	for _, item := range menu.Items {
		if item.Label == label {
			if item.Action == nil {
				t.Fatalf("status menu item %q has nil action", label)
			}
			item.Action()
			return
		}
	}
	t.Fatalf("status menu item %q not found", label)
}

type projectTaskSearchFixture struct {
	active atomic.Bool
	mu     sync.Mutex
	reads  []projectStatusQuery
	rows   map[string][]storage.TaskSummary
}

type projectStatusQuery struct {
	project  string
	statuses []string
}

func (f *projectTaskSearchFixture) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !f.active.Load() || r.Method != http.MethodGet || !strings.HasPrefix(r.URL.Path, "/v1/projects/") || !strings.HasSuffix(r.URL.Path, "/tasks") {
			next.ServeHTTP(w, r)
			return
		}
		project := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/projects/"), "/tasks")
		statuses := strings.Split(r.URL.Query().Get("status"), ",")
		f.mu.Lock()
		f.reads = append(f.reads, projectStatusQuery{project: project, statuses: append([]string(nil), statuses...)})
		f.mu.Unlock()
		allowed := make(map[string]bool, len(statuses))
		for _, status := range statuses {
			allowed[status] = true
		}
		rows := make([]storage.TaskSummary, 0, len(f.rows[project]))
		for _, row := range f.rows[project] {
			if allowed[row.Status] {
				rows = append(rows, row)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(rows)
	})
}

func (f *projectTaskSearchFixture) lastQuery() (projectStatusQuery, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.reads) == 0 {
		return projectStatusQuery{}, false
	}
	last := f.reads[len(f.reads)-1]
	return projectStatusQuery{project: last.project, statuses: append([]string(nil), last.statuses...)}, true
}

func (f *projectTaskSearchFixture) clearReads() {
	f.mu.Lock()
	f.reads = nil
	f.mu.Unlock()
}

func TestBrowserRestoresVisibleSavedTaskFilterAndSyncsStatusReset(t *testing.T) {
	doneID := "01a16c87-1234-4567-890a-123456789abc"
	tests := []struct {
		name            string
		saved           NavigationSelection
		projectOverride string
		wantProject     string
		wantProjectText string
		wantSearchText  string
		wantStatus      string
		wantVisible     map[string]bool
		tapActiveReset  bool
	}{
		{
			name: "restored ID filter under Active stays visible and Active click clears completed task",
			saved: NavigationSelection{
				Project:       "demo",
				ProjectFilter: "de",
				TaskFilter:    "#01a16c87",
				Status:        browserStatusActive,
			},
			wantProject:     "demo",
			wantProjectText: "de",
			wantSearchText:  "#01a16c87",
			wantStatus:      browserStatusActive,
			wantVisible:     map[string]bool{doneID: true},
			tapActiveReset:  true,
		},
		{
			name: "project override clears saved task filter and selects Active",
			saved: NavigationSelection{
				Project:    "demo",
				TaskFilter: "#01a16c87",
				Status:     browserStatusCompleted,
			},
			projectOverride: "beta",
			wantProject:     "beta",
			wantSearchText:  "",
			wantStatus:      browserStatusActive,
			wantVisible:     map[string]bool{"beta-active": true},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			search := &projectTaskSearchFixture{rows: map[string][]storage.TaskSummary{
				"demo": {
					{ID: doneID, Title: "Completed Windows check", Status: browserStatusDone},
					{ID: "demo-active", Title: "Active task", Status: browserStatusTodo},
					{ID: "demo-review", Title: "Review task", Status: browserStatusUserReview},
				},
				"beta": {
					{ID: "beta-active", Title: "Beta active task", Status: browserStatusTodo},
					{ID: "beta-done", Title: "Beta completed task", Status: browserStatusDone},
				},
			}}
			base := startEditorBrowser(t, search.wrap)
			if err := base.store.InsertProject(context.Background(), storage.Project{Ident: "beta", ChannelName: "beta", Kind: "adhoc"}); err != nil {
				t.Fatal(err)
			}
			prefsPath := filepath.Join(t.TempDir(), "navigation.json")
			prefs := NavigationPreferences{
				Favorites:  map[string]bool{},
				Selections: map[string]NavigationSelection{base.browser.endpoint: tt.saved},
			}
			if err := SaveNavigationPreferences(prefsPath, prefs); err != nil {
				t.Fatal(err)
			}
			search.active.Store(true)

			callbacks := newUICallbacks()
			b, err := NewBrowser(BrowserConfig{
				Client:          base.browser.client,
				Project:         tt.projectOverride,
				PreferencesPath: prefsPath,
				Dispatch:        callbacks.dispatch,
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { b.Close(); b.Wait(); callbacks.pump() })

			if b.projectSearch.Text != tt.wantProjectText {
				t.Errorf("initial projectSearch.Text\n Recv: %#v\n Want %#v", b.projectSearch.Text, tt.wantProjectText)
			}
			if b.taskSearch.Text != tt.wantSearchText {
				t.Errorf("initial taskSearch.Text\n Recv: %#v\n Want %#v", b.taskSearch.Text, tt.wantSearchText)
			}
			if b.selection.TaskFilter != tt.wantSearchText {
				t.Errorf("initial selection.TaskFilter\n Recv: %#v\n Want %#v", b.selection.TaskFilter, tt.wantSearchText)
			}
			if b.selection.Status != tt.wantStatus || b.statusSelect.Selected != browserStatusLabel(tt.wantStatus) {
				t.Errorf("initial status\n Recv: %#v (%#v)\n Want %#v (%#v)", b.selection.Status, b.statusSelect.Selected, tt.wantStatus, browserStatusLabel(tt.wantStatus))
			}

			b.Start(context.Background())
			waitBrowser(t, callbacks, func() bool {
				state := b.taskLists[b.activeWorkspaceID]
				return b.selectedProject == tt.wantProject && state != nil && !state.loading && visibleTaskIDsMatch(b.visibleTasks, tt.wantVisible)
			})

			saved, err := LoadNavigationPreferences(prefsPath)
			if err != nil {
				t.Fatal(err)
			}
			gotSelection := saved.Selections[workspaceSelectionKey(b.prefKey, b.activeWorkspaceID)]
			if gotSelection.TaskFilter != tt.wantSearchText || gotSelection.Status != tt.wantStatus {
				t.Errorf("persisted initial selection\n Recv: %#v\n Want filter=%#v status=%#v", gotSelection, tt.wantSearchText, tt.wantStatus)
			}

			if tt.tapActiveReset {
				search.clearReads()
				fynetest.Tap(b.statusShortcuts[browserStatusActive])
				waitBrowser(t, callbacks, func() bool {
					state := b.taskLists[b.activeWorkspaceID]
					return state != nil && !state.loading && !state.allStates && visibleTaskIDsMatch(b.visibleTasks, map[string]bool{"demo-active": true})
				})
				if b.taskSearch.Text != "" || b.selection.TaskFilter != "" {
					t.Errorf("Active click did not clear search\n Recv: text=%#v filter=%#v\n Want \"\"", b.taskSearch.Text, b.selection.TaskFilter)
				}
				query, ok := search.lastQuery()
				if !ok || !reflect.DeepEqual(query.statuses, browserTaskStatuses(browserStatusActive)) {
					t.Errorf("Active click query statuses\n Recv: %#v\n Want %#v", query, browserTaskStatuses(browserStatusActive))
				}
				savedAfter, err := LoadNavigationPreferences(prefsPath)
				if err != nil {
					t.Fatal(err)
				}
				afterSelection := savedAfter.Selections[workspaceSelectionKey(b.prefKey, b.activeWorkspaceID)]
				if afterSelection.TaskFilter != "" || afterSelection.Status != browserStatusActive {
					t.Errorf("persisted selection after Active click\n Recv: %#v\n Want empty filter and active status", afterSelection)
				}
			}
		})
	}
}

func TestBrowserProjectChangeResetsTaskFiltersAndSelectsActive(t *testing.T) {
	doneID := "01a16c87-1234-4567-890a-123456789abc"
	tests := []struct {
		name          string
		initialStatus string
		initialSearch string
		switchProject func(t *testing.T, b *Browser)
	}{
		{
			name:          "rail switch from Completed with ID search",
			initialStatus: browserStatusCompleted,
			initialSearch: "#01a16c87",
			switchProject: func(t *testing.T, b *Browser) {
				for i, item := range b.visibleProjects {
					if item.Ident == "beta" {
						b.projects.Select(i)
						return
					}
				}
				t.Fatal("beta project not found in rail")
			},
		},
		{
			name:          "rail switch from All with title search",
			initialStatus: browserStatusAll,
			initialSearch: "Completed",
			switchProject: func(t *testing.T, b *Browser) {
				for i, item := range b.visibleProjects {
					if item.Ident == "beta" {
						b.projects.Select(i)
						return
					}
				}
				t.Fatal("beta project not found in rail")
			},
		},
		{
			name:          "rail switch from User Review with search",
			initialStatus: browserStatusUserReview,
			initialSearch: "Review",
			switchProject: func(t *testing.T, b *Browser) {
				for i, item := range b.visibleProjects {
					if item.Ident == "beta" {
						b.projects.Select(i)
						return
					}
				}
				t.Fatal("beta project not found in rail")
			},
		},
		{
			name:          "rail switch from Active with completed ID search",
			initialStatus: browserStatusActive,
			initialSearch: "#01a16c87",
			switchProject: func(t *testing.T, b *Browser) {
				for i, item := range b.visibleProjects {
					if item.Ident == "beta" {
						b.projects.Select(i)
						return
					}
				}
				t.Fatal("beta project not found in rail")
			},
		},
		{
			name:          "direct selectProject from Done with search",
			initialStatus: browserStatusDone,
			initialSearch: "Completed",
			switchProject: func(_ *testing.T, b *Browser) {
				b.selectProject("beta")
			},
		},
		{
			name:          "switch through empty project to beta",
			initialStatus: browserStatusCompleted,
			initialSearch: "#01a16c87",
			switchProject: func(t *testing.T, b *Browser) {
				b.selectProject("")
				if b.taskSearch.Text != "" || b.selection.TaskFilter != "" || b.selection.Status != browserStatusActive {
					t.Errorf("selectProject(\"\") did not reset task filters\n Recv: text=%#v filter=%#v status=%#v\n Want empty filter and active", b.taskSearch.Text, b.selection.TaskFilter, b.selection.Status)
				}
				b.selectProject("beta")
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			search := &projectTaskSearchFixture{rows: map[string][]storage.TaskSummary{
				"demo": {
					{ID: doneID, Title: "Completed task", Status: browserStatusDone},
					{ID: "demo-active", Title: "Demo active", Status: browserStatusTodo},
					{ID: "demo-review", Title: "Demo review", Status: browserStatusUserReview},
				},
				"beta": {
					{ID: "beta-active", Title: "Beta active", Status: browserStatusTodo},
					{ID: "beta-review", Title: "Beta review", Status: browserStatusUserReview},
					{ID: "beta-done", Title: "Beta completed", Status: browserStatusDone},
				},
			}}
			fixture := startEditorBrowser(t, search.wrap)
			b := fixture.browser
			prefsPath := filepath.Join(t.TempDir(), "navigation.json")
			b.prefsPath = prefsPath
			if err := fixture.store.InsertProject(context.Background(), storage.Project{Ident: "beta", ChannelName: "beta", Kind: "adhoc"}); err != nil {
				t.Fatal(err)
			}
			b.Refresh()
			waitBrowser(t, fixture.callbacks, func() bool { return projectExists(b.projectItems, "beta") })

			search.active.Store(true)
			b.selectStatus(tt.initialStatus)
			waitBrowser(t, fixture.callbacks, func() bool {
				state := b.taskLists[b.activeWorkspaceID]
				return state != nil && !state.loading && state.status == tt.initialStatus
			})
			b.taskSearch.SetText(tt.initialSearch)
			waitBrowser(t, fixture.callbacks, func() bool {
				state := b.taskLists[b.activeWorkspaceID]
				return state != nil && !state.loading && state.allStates && b.selection.TaskFilter == tt.initialSearch
			})

			search.clearReads()
			tt.switchProject(t, b)
			waitBrowser(t, fixture.callbacks, func() bool {
				state := b.taskLists[b.activeWorkspaceID]
				return b.selectedProject == "beta" && state != nil && !state.loading && !state.allStates && visibleTaskIDsMatch(b.visibleTasks, map[string]bool{"beta-active": true})
			})

			if b.taskSearch.Text != "" {
				t.Errorf("taskSearch.Text after project switch\n Recv: %#v\n Want %#v", b.taskSearch.Text, "")
			}
			if b.selection.TaskFilter != "" {
				t.Errorf("selection.TaskFilter after project switch\n Recv: %#v\n Want %#v", b.selection.TaskFilter, "")
			}
			if b.selection.Status != browserStatusActive || b.statusSelect.Selected != "Active" {
				t.Errorf("status after project switch\n Recv: %#v (%#v)\n Want %#v (%#v)", b.selection.Status, b.statusSelect.Selected, browserStatusActive, "Active")
			}
			if b.statusShortcuts[browserStatusActive].Importance != widget.HighImportance {
				t.Errorf("Active shortcut importance\n Recv: %#v\n Want %#v", b.statusShortcuts[browserStatusActive].Importance, widget.HighImportance)
			}
			query, ok := search.lastQuery()
			if !ok || query.project != "beta" || !reflect.DeepEqual(query.statuses, browserTaskStatuses(browserStatusActive)) {
				t.Errorf("gateway query after project switch\n Recv: %#v\n Want project=\"beta\" statuses=%#v", query, browserTaskStatuses(browserStatusActive))
			}
			saved, err := LoadNavigationPreferences(prefsPath)
			if err != nil {
				t.Fatal(err)
			}
			gotSelection := saved.Selections[workspaceSelectionKey(b.prefKey, b.activeWorkspaceID)]
			if gotSelection.Project != "beta" || gotSelection.Status != browserStatusActive || gotSelection.TaskFilter != "" {
				t.Errorf("persisted selection after project switch\n Recv: %#v\n Want project=\"beta\" status=%#v task_filter=\"\"", gotSelection, browserStatusActive)
			}
		})
	}
}

func TestBrowserExplicitStatusActionsClearTaskSearch(t *testing.T) {
	doneID := "01a16c87-1234-4567-890a-123456789abc"
	allIDs := map[string]bool{
		doneID:        true,
		"demo-active": true,
		"demo-review": true,
	}
	tests := []struct {
		name          string
		initialStatus string
		initialSearch string
		trigger       func(t *testing.T, b *Browser)
		wantStatus    string
		wantVisible   map[string]bool
	}{
		{
			name:          "Active shortcut clears search when Active is already selected",
			initialStatus: browserStatusActive,
			initialSearch: "#01a16c87",
			trigger: func(_ *testing.T, b *Browser) {
				fynetest.Tap(b.statusShortcuts[browserStatusActive])
			},
			wantStatus:  browserStatusActive,
			wantVisible: map[string]bool{"demo-active": true},
		},
		{
			name:          "User Review shortcut clears search when User Review is already selected",
			initialStatus: browserStatusUserReview,
			initialSearch: "#01a16c87",
			trigger: func(_ *testing.T, b *Browser) {
				fynetest.Tap(b.statusShortcuts[browserStatusUserReview])
			},
			wantStatus:  browserStatusUserReview,
			wantVisible: map[string]bool{"demo-review": true},
		},
		{
			name:          "Completed shortcut clears search when Completed is already selected",
			initialStatus: browserStatusCompleted,
			initialSearch: "demo-active",
			trigger: func(_ *testing.T, b *Browser) {
				fynetest.Tap(b.statusShortcuts[browserStatusCompleted])
			},
			wantStatus:  browserStatusCompleted,
			wantVisible: map[string]bool{doneID: true},
		},
		{
			name:          "All menu item clears search when All is already selected",
			initialStatus: browserStatusAll,
			initialSearch: "#01a16c87",
			trigger: func(t *testing.T, b *Browser) {
				triggerStatusMenuItem(t, b, "All")
			},
			wantStatus:  browserStatusAll,
			wantVisible: allIDs,
		},
		{
			name:          "User Review menu item clears search when User Review is already selected",
			initialStatus: browserStatusUserReview,
			initialSearch: "demo-active",
			trigger: func(t *testing.T, b *Browser) {
				triggerStatusMenuItem(t, b, "User Review")
			},
			wantStatus:  browserStatusUserReview,
			wantVisible: map[string]bool{"demo-review": true},
		},
		{
			name:          "All menu item from Active clears search and shows all tasks",
			initialStatus: browserStatusActive,
			initialSearch: "demo-active",
			trigger: func(t *testing.T, b *Browser) {
				triggerStatusMenuItem(t, b, "All")
			},
			wantStatus:  browserStatusAll,
			wantVisible: allIDs,
		},
		{
			name:          "User Review shortcut from Active clears search",
			initialStatus: browserStatusActive,
			initialSearch: "#01a16c87",
			trigger: func(_ *testing.T, b *Browser) {
				fynetest.Tap(b.statusShortcuts[browserStatusUserReview])
			},
			wantStatus:  browserStatusUserReview,
			wantVisible: map[string]bool{"demo-review": true},
		},
		{
			name:          "openTaskFromProject clears search even when All is already selected",
			initialStatus: browserStatusAll,
			initialSearch: "nonexistent",
			trigger: func(_ *testing.T, b *Browser) {
				b.openTaskFromProject("demo", "demo-active")
			},
			wantStatus:  browserStatusAll,
			wantVisible: allIDs,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			search := &projectTaskSearchFixture{rows: map[string][]storage.TaskSummary{
				"demo": {
					{ID: doneID, Title: "Completed task", Status: browserStatusDone},
					{ID: "demo-active", Title: "Active task", Status: browserStatusTodo},
					{ID: "demo-review", Title: "Review task", Status: browserStatusUserReview},
				},
			}}
			fixture := startEditorBrowser(t, search.wrap)
			b := fixture.browser
			prefsPath := filepath.Join(t.TempDir(), "navigation.json")
			b.prefsPath = prefsPath
			search.active.Store(true)

			b.selectStatus(tt.initialStatus)
			waitBrowser(t, fixture.callbacks, func() bool {
				state := b.taskLists[b.activeWorkspaceID]
				return state != nil && !state.loading && state.status == tt.initialStatus
			})
			b.taskSearch.SetText(tt.initialSearch)
			waitBrowser(t, fixture.callbacks, func() bool {
				state := b.taskLists[b.activeWorkspaceID]
				return state != nil && !state.loading && state.allStates && b.selection.TaskFilter == tt.initialSearch
			})

			search.clearReads()
			tt.trigger(t, b)
			wantAllStates := tt.wantStatus == browserStatusAll
			waitBrowser(t, fixture.callbacks, func() bool {
				state := b.taskLists[b.activeWorkspaceID]
				return state != nil && !state.loading && state.status == tt.wantStatus && state.allStates == wantAllStates && visibleTaskIDsMatch(b.visibleTasks, tt.wantVisible)
			})

			if b.taskSearch.Text != "" {
				t.Errorf("taskSearch.Text after status action\n Recv: %#v\n Want %#v", b.taskSearch.Text, "")
			}
			if b.selection.TaskFilter != "" {
				t.Errorf("selection.TaskFilter after status action\n Recv: %#v\n Want %#v", b.selection.TaskFilter, "")
			}
			if b.selection.Status != tt.wantStatus || b.statusSelect.Selected != browserStatusLabel(tt.wantStatus) {
				t.Errorf("status after status action\n Recv: %#v (%#v)\n Want %#v (%#v)", b.selection.Status, b.statusSelect.Selected, tt.wantStatus, browserStatusLabel(tt.wantStatus))
			}
			query, ok := search.lastQuery()
			if !ok || !reflect.DeepEqual(query.statuses, browserTaskStatuses(tt.wantStatus)) {
				t.Errorf("gateway query statuses\n Recv: %#v\n Want %#v", query, browserTaskStatuses(tt.wantStatus))
			}
			saved, err := LoadNavigationPreferences(prefsPath)
			if err != nil {
				t.Fatal(err)
			}
			gotSelection := saved.Selections[workspaceSelectionKey(b.prefKey, b.activeWorkspaceID)]
			if gotSelection.Status != tt.wantStatus || gotSelection.TaskFilter != "" {
				t.Errorf("persisted selection after status action\n Recv: %#v\n Want status=%#v task_filter=\"\"", gotSelection, tt.wantStatus)
			}
		})
	}
}

func TestBrowserRefreshLeavesCheckoutReportToLocalClient(t *testing.T) {
	tests := []struct {
		name    string
		managed bool
		want    int32
	}{
		{name: "desktop with a local client only reads checkouts", managed: true, want: 0},
		{name: "desktop without a local client reports its workspaces", want: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var reports atomic.Int32
			fixture := startEditorBrowser(t, func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodPut && r.URL.Path == "/v1/checkouts" {
						reports.Add(1)
					}
					next.ServeHTTP(w, r)
				})
			})
			b := fixture.browser
			waitBrowser(t, fixture.callbacks, func() bool { return !b.projectLoading })
			if tt.managed {
				b.clientConfigPath = filepath.Join(t.TempDir(), "client.yml")
			}
			before := reports.Load()
			b.refreshOnUI()
			waitBrowser(t, fixture.callbacks, func() bool { return !b.projectLoading })
			if got := reports.Load() - before; got != tt.want {
				t.Errorf("checkout reports after refresh\n Recv: %#v\n Want %#v", got, tt.want)
			}
		})
	}
}
