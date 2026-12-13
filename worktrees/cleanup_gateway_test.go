package worktrees_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	server "github.com/nitecon/amux/gateway"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/identity/agent"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worktrees"
)

type cleanupGatewayFixture struct {
	store         *storage.Store
	project, path string
	running, kept string
	options       worktrees.CleanupOptions
}

// newCleanupGatewayFixture runs a real gateway with a worker busy on an
// unrelated in-progress task and a done task whose worktree holds local work.
// wrap may intercept requests before the gateway handles them.
func newCleanupGatewayFixture(t *testing.T, wrap func(http.Handler) http.Handler) cleanupGatewayFixture {
	t.Helper()
	ctx := context.Background()
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "cleanup.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.InsertProject(ctx, storage.Project{Ident: "demo", ChannelName: "internal", RoomID: "demo", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	owner := agent.Origin{SessionID: "33333333-3333-4333-8333-333333333333", InstanceID: "44444444-4444-4444-8444-444444444444", Provider: "claude", OS: "linux"}
	running, err := store.InsertTask(ctx, storage.TaskInsert{Project: "demo", Title: "unrelated work", Reporter: "fixture"}, &owner)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.TransitionTask(ctx, "demo", running.ID, "in_progress", &owner); err != nil {
		t.Fatal(err)
	}
	conversation, err := store.CreateConversation(ctx, "demo", running.ID, &owner)
	if err != nil {
		t.Fatal(err)
	}
	kept, err := store.InsertTask(ctx, storage.TaskInsert{Project: "demo", Title: "finished with local work", Reporter: "fixture"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateTaskWorkflow(ctx, "demo", kept.ID, storage.TaskWorkflowUpdate{Status: "done", Changeset: json.RawMessage(`null`), Policy: storage.TaskTransitionPolicy{HumanRequest: true}}, nil); err != nil {
		t.Fatal(err)
	}
	project, root, path := managedFixture(t, kept.ID)
	if err := os.WriteFile(filepath.Join(path, "local.txt"), []byte("unpublished"), 0600); err != nil {
		t.Fatal(err)
	}
	handler, err := server.NewHandler(store, "cleanup-key")
	if err != nil {
		t.Fatal(err)
	}
	if wrap != nil {
		handler = wrap(handler)
	}
	host := httptest.NewServer(handler)
	t.Cleanup(host.Close)
	client, err := gatewayclient.New(host.URL, "cleanup-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	return cleanupGatewayFixture{store: store, project: project, path: path, running: running.ID, kept: kept.ID,
		options: worktrees.CleanupOptions{Client: client, Root: root, Project: "demo", Slots: 1, ManagedCount: 2,
			Run: storage.WorkerRun{Project: "demo", ConversationID: conversation.ID, Owner: owner}}}
}

// assertReportedOnce checks that cleanup kept the worktree, reported it in one
// project thread, and put no task on the user.
func (f cleanupGatewayFixture) assertReportedOnce(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	if open, err := f.store.OpenTaskQuestions(ctx, ""); err != nil || len(open) != 0 {
		t.Fatalf("cleanup opened task questions: %+v, %v", open, err)
	}
	for _, id := range []string{f.running, f.kept} {
		detail, err := f.store.Task(ctx, "demo", id)
		if err != nil || detail.Task.WaitingOnUser {
			t.Fatalf("task %s waiting on the user after cleanup: %+v, %v", id, detail, err)
		}
	}
	threads, err := f.store.ListProjectMessageThreads(ctx, "demo", storage.ProjectMessageThreadFilter{Limit: 10})
	if err != nil || len(threads.Threads) != 1 {
		t.Fatalf("project notices=%+v, %v; want one for the unchanged candidate set", threads, err)
	}
	if _, err := os.Stat(f.path); err != nil {
		t.Fatalf("worktree with local work was removed: %v", err)
	}
}

// Repeated cleanup passes run by a worker busy with an unrelated task report
// kept worktrees once to the project and never put that task on the user.
func TestCleanupAgainstGatewayLeavesUnrelatedRunningTaskAlone(t *testing.T) {
	f := newCleanupGatewayFixture(t, nil)
	for i := 0; i < 3; i++ {
		if err := worktrees.New(f.project).Cleanup(context.Background(), f.options); err != nil {
			t.Fatal(err)
		}
	}
	f.assertReportedOnce(t)
}

// A second worker's pass that overlaps the first pass's unacknowledged notice
// must not post its own copy of the same report.
func TestOverlappingCleanupPassesReportOnce(t *testing.T) {
	posting, release := make(chan struct{}), make(chan struct{})
	var posts atomic.Int32
	f := newCleanupGatewayFixture(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && r.URL.Path == "/v1/projects/demo/messages" && posts.Add(1) == 1 {
				close(posting)
				<-release // Hold the first acknowledgement.
			}
			next.ServeHTTP(w, r)
		})
	})
	first := make(chan error, 1)
	go func() { first <- worktrees.New(f.project).Cleanup(context.Background(), f.options) }()
	<-posting
	second := worktrees.New(f.project).Cleanup(context.Background(), f.options)
	close(release)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	if second != nil {
		t.Fatal(second)
	}
	if err := worktrees.New(f.project).Cleanup(context.Background(), f.options); err != nil {
		t.Fatal(err)
	}
	if posts.Load() != 1 {
		t.Fatalf("project message posts=%d, want 1", posts.Load())
	}
	f.assertReportedOnce(t)
}
