package desktop

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	fynetest "fyne.io/fyne/v2/test"
	server "github.com/nitecon/amux/gateway"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
)

// TestBrowserStatusFiltersShowGatewayTasks loads a gateway task list holding
// every status and checks each Tasks filter shows exactly its tasks.
func TestBrowserStatusFiltersShowGatewayTasks(t *testing.T) {
	app := fynetest.NewApp()
	app.Settings().SetTheme(WorkspaceTheme())
	t.Cleanup(app.Quit)
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "filters.db")
	store, err := storage.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err := store.InsertProject(ctx, storage.Project{Ident: "demo", ChannelName: "demo", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	statuses := []string{"todo", "in_progress", "stalled", "user_review", "done", "cancelled"}
	ids := map[string]string{}
	for _, status := range statuses {
		task, err := store.InsertTask(ctx, storage.TaskInsert{Project: "demo", Title: status, Reporter: "user"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		ids[status] = task.ID
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	for status, id := range ids {
		if _, err := db.ExecContext(ctx, `UPDATE tasks SET status=?, done_at=CASE WHEN ?='done' THEN ? END WHERE id=?`, status, status, time.Now().UnixMilli(), id); err != nil {
			t.Fatal(err)
		}
	}
	handler, err := server.NewHandler(store, "filters-key")
	if err != nil {
		t.Fatal(err)
	}
	var failTasks atomic.Bool
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failTasks.Load() && r.Method == http.MethodGet && r.URL.Path == "/v1/projects/demo/tasks" {
			http.Error(w, `{"error":"boom"}`, http.StatusInternalServerError)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(host.Close)
	t.Cleanup(func() { handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(ctx) })
	client, err := gatewayclient.New(host.URL, "filters-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	callbacks := newUICallbacks()
	b, err := NewBrowser(BrowserConfig{Client: client, Dispatch: callbacks.dispatch})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { b.Close(); b.Wait(); callbacks.pump() })
	b.Start(ctx)
	visible := func() []string {
		var out []string
		for _, task := range b.visibleTasks {
			out = append(out, task.Title)
		}
		sort.Strings(out)
		return out
	}
	for _, tc := range []struct {
		filter string
		want   []string
	}{
		{"Active", []string{"in_progress", "stalled", "todo"}},
		{"User Review", []string{"user_review"}},
		{"Completed", []string{"cancelled", "done"}},
		{"Active", []string{"in_progress", "stalled", "todo"}},
	} {
		b.statusSelect.SetSelected(tc.filter)
		want := tc.want
		waitBrowser(t, callbacks, func() bool { return equalStrings(visible(), want) && b.taskListError.Hidden })
	}
	// A failed load must surface in the task panel, not as a silent empty list.
	failTasks.Store(true)
	b.statusSelect.SetSelected("User Review")
	waitBrowser(t, callbacks, func() bool {
		return !b.taskListError.Hidden && strings.Contains(b.taskListError.Text, "Tasks unavailable") && len(b.visibleTasks) == 0
	})
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
