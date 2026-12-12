package worktrees_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	server "github.com/nitecon/amux/gateway"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/identity/agent"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worktrees"
)

// Repeated cleanup passes run by a worker busy with an unrelated task report
// kept worktrees once to the project and never put that task on the user.
func TestCleanupAgainstGatewayLeavesUnrelatedRunningTaskAlone(t *testing.T) {
	ctx := context.Background()
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "cleanup.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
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
	finished, err := store.InsertTask(ctx, storage.TaskInsert{Project: "demo", Title: "finished with local work", Reporter: "fixture"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateTaskWorkflow(ctx, "demo", finished.ID, storage.TaskWorkflowUpdate{Status: "done", Changeset: json.RawMessage(`null`), Policy: storage.TaskTransitionPolicy{HumanRequest: true}}, nil); err != nil {
		t.Fatal(err)
	}
	project, root, path := managedFixture(t, finished.ID)
	if err := os.WriteFile(filepath.Join(path, "local.txt"), []byte("unpublished"), 0600); err != nil {
		t.Fatal(err)
	}
	handler, err := server.NewHandler(store, "cleanup-key")
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(handler)
	defer host.Close()
	client, err := gatewayclient.New(host.URL, "cleanup-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	options := worktrees.CleanupOptions{Client: client, Root: root, Project: "demo", Slots: 1, ManagedCount: 2,
		Run: storage.WorkerRun{Project: "demo", ConversationID: conversation.ID, Owner: owner}}
	for i := 0; i < 3; i++ {
		if err := worktrees.New(project).Cleanup(ctx, options); err != nil {
			t.Fatal(err)
		}
	}
	if open, err := store.OpenTaskQuestions(ctx, ""); err != nil || len(open) != 0 {
		t.Fatalf("cleanup opened task questions: %+v, %v", open, err)
	}
	for _, id := range []string{running.ID, finished.ID} {
		detail, err := store.Task(ctx, "demo", id)
		if err != nil || detail.Task.WaitingOnUser {
			t.Fatalf("task %s waiting on the user after cleanup: %+v, %v", id, detail, err)
		}
	}
	threads, err := store.ListProjectMessageThreads(ctx, "demo", storage.ProjectMessageThreadFilter{Limit: 10})
	if err != nil || len(threads.Threads) != 1 {
		t.Fatalf("project notices=%+v, %v; want one for the unchanged candidate set", threads, err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("worktree with local work was removed: %v", err)
	}
}
