package worksubmission

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nitecon/amux/identity/agent"
	"github.com/nitecon/amux/storage"
)

func TestAlreadyLiveCompletionRequiresCommitOnDefaultBranch(t *testing.T) {
	ctx := t.Context()
	f := newFixture(t)
	store, client, repository, _ := integrationGateway(t, f)
	author := agent.Origin{SessionID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", InstanceID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", Provider: "claude", OS: "linux"}
	task, err := store.InsertTask(ctx, storage.TaskInsert{Project: "demo", Title: "Already delivered", Reporter: "test"}, &author)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.TransitionTask(ctx, "demo", task.ID, "in_progress", &author); err != nil {
		t.Fatal(err)
	}
	// The work landed on main before this task's checkout existed.
	write(t, filepath.Join(f.root, "live.txt"), "live\n")
	f.git(t, f.root, "add", "live.txt")
	f.git(t, f.root, "commit", "-m", "Deliver the work on main")
	f.git(t, f.root, "push")
	live := f.head(t)
	branch := "amux/" + task.ID
	f.git(t, f.root, "checkout", "-b", branch)
	write(t, filepath.Join(f.root, "unmerged.txt"), "unmerged\n")
	f.git(t, f.root, "add", "unmerged.txt")
	f.git(t, f.root, "commit", "-m", "Unmerged task work")
	f.git(t, f.root, "push", "-u", "origin", branch)
	unmerged := f.head(t)
	if _, err := store.BindTaskCheckout(ctx, "demo", task.ID, storage.TaskCheckoutBinding{
		Repository: repository, Remote: "origin", Branch: branch, Prefix: "amux/", DefaultBranch: "main", Published: true,
	}, &author); err != nil {
		t.Fatal(err)
	}
	changes := json.RawMessage(`["live.txt"]`)
	if _, err := store.UpdateTaskWorkflow(ctx, "demo", task.ID, storage.TaskWorkflowUpdate{Status: "done", Changeset: changes}, &author); !errors.Is(err, storage.ErrTaskConflict) || !strings.Contains(err.Error(), "submit_work") {
		t.Fatalf("expected the managed software refusal without live_commit: %v", err)
	}

	if err := VerifyLiveCommit(ctx, client, "demo", task.ID, f.root, unmerged); err == nil || !strings.Contains(err.Error(), "is not on origin/main") {
		t.Fatalf("accepted a commit that is not on main: %v", err)
	}
	if err := VerifyLiveCommit(ctx, client, "demo", task.ID, f.root, live[:12]); err == nil {
		t.Fatal("accepted an abbreviated commit hash")
	}
	if _, err := store.UpdateTaskWorkflow(ctx, "demo", task.ID, storage.TaskWorkflowUpdate{Status: "user_review", LiveCommit: live}, &author); !errors.Is(err, storage.ErrTaskConflict) {
		t.Fatalf("live_commit was accepted outside task_done: %v", err)
	}

	if err := VerifyLiveCommit(ctx, client, "demo", task.ID, f.root, live); err != nil {
		t.Fatal(err)
	}
	conversation, err := store.CreateConversation(ctx, "demo", task.ID, &author)
	if err != nil {
		t.Fatal(err)
	}
	args, _ := json.Marshal(map[string]any{"id": task.ID, "changeset": changes, "live_commit": live})
	result, err := client.CallTaskToolWithGoal(ctx, "demo", conversation.ID, author, nil, "task_done", args)
	if err != nil || result.IsError {
		t.Fatalf("already-live completion failed: %+v %v", result, err)
	}
	detail, err := store.Task(ctx, "demo", task.ID)
	if err != nil || detail.Task.Status != "done" {
		t.Fatalf("task was not completed: %+v %v", detail, err)
	}
	evidence := "Completed as already live: commit " + live + " is on origin/main."
	found := false
	for _, comment := range detail.Comments {
		found = found || comment.Content == evidence
	}
	if !found {
		t.Fatalf("completion evidence missing from the task thread: %+v", detail.Comments)
	}
}
