package worktrees_test

import (
	"context"
	"encoding/json"
	"github.com/google/uuid"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/identity/agent"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worktrees"
)

const (
	taskInUse       = "33333333-3333-4333-8333-333333333333"
	taskBuildOutput = "44444444-4444-4444-8444-444444444444"
	taskIntegrated  = "55555555-5555-4555-8555-555555555555"
	taskUnpublished = "66666666-6666-4666-8666-666666666666"
)

// cleanupQuestions records which task each cleanup question was asked on and
// whether it carried an agent origin.
type cleanupQuestions struct {
	mu       sync.Mutex
	tasks    []string
	ids      []string
	resolved []string
	agents   int
	// failResolve makes the gateway reject resolutions, as during an outage.
	failResolve bool
}

func (q *cleanupQuestions) resolutions() []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	return append([]string(nil), q.resolved...)
}

func (q *cleanupQuestions) asked() []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	return append([]string(nil), q.tasks...)
}

// closedTaskGateway reports every task as done with no subtasks; the running
// agent's conversation belongs to the unrelated task taskTwo.
func closedTaskGateway(t *testing.T) (*gatewayclient.Client, *cleanupQuestions) {
	t.Helper()
	questions := &cleanupQuestions{}
	return testGateway(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/subtasks"), r.URL.Path == "/v1/questions":
			_, _ = w.Write([]byte("[]"))
		case strings.Contains(r.URL.Path, "/conversations/"):
			_ = json.NewEncoder(w).Encode(storage.Conversation{ID: taskTwo, ProjectIdent: "demo", TaskID: taskTwo})
		case strings.HasSuffix(r.URL.Path, "/questions") && r.Method == http.MethodPost:
			questions.mu.Lock()
			questions.tasks = append(questions.tasks, strings.TrimSuffix(strings.Split(r.URL.Path, "/tasks/")[1], "/questions"))
			if r.Header.Get("X-Agent-Session-Id") != "" {
				questions.agents++
			}
			id := uuid.NewString()
			questions.ids = append(questions.ids, id)
			questions.mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(storage.TaskQuestion{ID: id})
		case strings.HasSuffix(r.URL.Path, "/resolve") && r.Method == http.MethodPost:
			questions.mu.Lock()
			if questions.failResolve {
				questions.mu.Unlock()
				http.Error(w, "gateway unavailable", http.StatusServiceUnavailable)
				return
			}
			parts := strings.Split(r.URL.Path, "/")
			questions.resolved = append(questions.resolved, parts[len(parts)-4]+"/"+parts[len(parts)-2])
			questions.mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case strings.HasSuffix(r.URL.Path, "/checkout-binding"):
			_, _ = w.Write([]byte("null"))
		default:
			id := strings.Split(r.URL.Path, "/tasks/")[1]
			_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "project_ident": "demo", "title": "closed " + id[:4], "status": "done"})
		}
	}), questions
}

func runningUnrelatedTask(client *gatewayclient.Client, root string) worktrees.CleanupOptions {
	return worktrees.CleanupOptions{Client: client, Root: root, Project: "demo", Slots: 1, ManagedCount: 4,
		Run: storage.WorkerRun{Project: "demo", ConversationID: taskTwo, Owner: agent.Origin{SessionID: "session", InstanceID: "instance", Provider: "claude", OS: "linux"}}}
}

func commitFile(t *testing.T, directory, name, content, message string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(directory, name), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, directory, "add", name)
	runGitTest(t, directory, "commit", "-m", message)
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// The exit fixture: at the worktree limit, closed-task worktrees that are in
// use, hold only ignored build output, or are already integrated are handled
// without a question; the one holding unpublished commits is asked about once.
func TestCleanupAtLimitDecidesForItselfAndAsksOncePerWorktree(t *testing.T) {
	ctx := context.Background()
	project, root, inUse := managedFixture(t, taskInUse)
	path := func(task string) string { return filepath.Join(root, "demo", task) }
	for _, task := range []string{taskBuildOutput, taskIntegrated, taskUnpublished} {
		addManagedWorktree(t, project, path(task), task)
	}

	// Build output only: the ignored target/ directory.
	if err := os.MkdirAll(filepath.Join(path(taskBuildOutput), "target"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path(taskBuildOutput), "target", "binary"), []byte("build"), 0600); err != nil {
		t.Fatal(err)
	}

	// Integrated: the submitted commit was merged into main, and the worktree
	// then took the merge commit from origin/main. Its head is in origin/main
	// but is not an ancestor of the published task branch.
	integrated := path(taskIntegrated)
	commitFile(t, integrated, "feature", "done", "task submission")
	runGitTest(t, integrated, "push", "origin", "amux/"+taskIntegrated)
	runGitTest(t, project, "merge", "--no-ff", "-m", "integrate task", "amux/"+taskIntegrated)
	runGitTest(t, project, "push", "origin", "main")
	runGitTest(t, integrated, "fetch", "origin")
	runGitTest(t, integrated, "merge", "origin/main")

	// Unpublished: a commit that exists only in this worktree.
	unpublished := path(taskUnpublished)
	commitFile(t, unpublished, "local", "only here", "unpublished work")

	client, questions := closedTaskGateway(t)
	options := runningUnrelatedTask(client, root)
	checkouts := worktrees.New(project)

	lease, err := worktrees.New(inUse).LockCheckout()
	if err != nil {
		t.Fatal(err)
	}
	for pass := 0; pass < 3; pass++ {
		if err := checkouts.Cleanup(ctx, options); err != nil {
			t.Fatal(err)
		}
	}
	if !exists(inUse) {
		t.Error("in-use worktree was removed")
	}
	if exists(path(taskBuildOutput)) {
		t.Error("worktree holding only ignored build output was kept")
	}
	if exists(integrated) {
		t.Error("worktree whose commits are all in origin/main was kept")
	}
	if !exists(unpublished) {
		t.Fatal("worktree holding unpublished commits was removed")
	}
	if asked := questions.asked(); len(asked) != 1 || asked[0] != taskUnpublished {
		t.Errorf("questions asked on %v, want exactly one on the unpublished worktree's own task %s", asked, taskUnpublished)
	}
	if questions.agents != 0 {
		t.Error("cleanup question was asked as the running agent")
	}
	if resolved := questions.resolutions(); len(resolved) != 0 {
		t.Errorf("questions resolved without a removed asked-about worktree: %v", resolved)
	}

	// The in-use worktree goes silently once its execution ends.
	_ = lease.Close()
	if err := checkouts.Cleanup(ctx, options); err != nil {
		t.Fatal(err)
	}
	if exists(inUse) {
		t.Error("released worktree was not removed")
	}
	if asked := questions.asked(); len(asked) != 1 {
		t.Errorf("questions after release: %v, want still one", asked)
	}

	// The answer is remembered until the worktree changes.
	commitFile(t, unpublished, "local", "changed", "more unpublished work")
	for pass := 0; pass < 2; pass++ {
		if err := checkouts.Cleanup(ctx, options); err != nil {
			t.Fatal(err)
		}
	}
	if asked := questions.asked(); len(asked) != 2 || asked[1] != taskUnpublished {
		t.Errorf("questions after the worktree changed: %v, want one more on %s", asked, taskUnpublished)
	}

	// Publishing the work without answering lets cleanup finish without another
	// question and resolves the questions that no longer have a worktree.
	runGitTest(t, unpublished, "push", "origin", "amux/"+taskUnpublished)
	if err := checkouts.Cleanup(ctx, options); err != nil {
		t.Fatal(err)
	}
	if exists(unpublished) {
		t.Error("published worktree was not removed")
	}
	if asked := questions.asked(); len(asked) != 2 {
		t.Errorf("questions after publishing: %v, want still two", asked)
	}
	// Removal resolves both questions asked about this worktree and nothing else.
	want := []string{taskUnpublished + "/" + questions.ids[0], taskUnpublished + "/" + questions.ids[1]}
	if resolved := questions.resolutions(); strings.Join(resolved, ",") != strings.Join(want, ",") {
		t.Errorf("resolved questions %v, want %v", resolved, want)
	}
	if err := checkouts.Cleanup(ctx, options); err != nil {
		t.Fatal(err)
	}
	if resolved := questions.resolutions(); len(resolved) != 2 {
		t.Errorf("questions resolved again on a later pass: %v", resolved)
	}
}

// A branch that was never published but whose head is already in origin/main
// has no local work, including when the worktree is on a detached head.
func TestCleanupRemovesWorktreeContainedInDefaultBranch(t *testing.T) {
	for _, detached := range []bool{false, true} {
		project, root, path := managedFixture(t, taskOne)
		remote := strings.TrimSpace(runGitTest(t, project, "remote", "get-url", "origin"))
		runGitTest(t, remote, "update-ref", "-d", "refs/heads/amux/"+taskOne)
		if detached {
			runGitTest(t, path, "checkout", "--detach")
		}
		client, questions := closedTaskGateway(t)
		if err := worktrees.New(project).Cleanup(context.Background(), runningUnrelatedTask(client, root)); err != nil {
			t.Fatal(err)
		}
		if exists(path) {
			t.Errorf("detached=%v: worktree with no local commits was kept", detached)
		}
		if asked := questions.asked(); len(asked) != 0 {
			t.Errorf("detached=%v: questions asked on %v", detached, asked)
		}
	}
}

// Tracked uncommitted changes need a decision, asked on the worktree's own task.
func TestCleanupAsksOnOwnTaskForUncommittedChanges(t *testing.T) {
	project, root, path := managedFixture(t, taskOne)
	if err := os.WriteFile(filepath.Join(path, "file"), []byte("edited"), 0600); err != nil {
		t.Fatal(err)
	}
	client, questions := closedTaskGateway(t)
	for pass := 0; pass < 2; pass++ {
		if err := worktrees.New(project).Cleanup(context.Background(), runningUnrelatedTask(client, root)); err != nil {
			t.Fatal(err)
		}
	}
	if !exists(path) {
		t.Fatal("worktree with uncommitted changes was removed")
	}
	if asked := questions.asked(); len(asked) != 1 || asked[0] != taskOne {
		t.Errorf("questions asked on %v, want exactly one on %s", asked, taskOne)
	}
}

// A remote that cannot be reached is retried, not turned into a question.
func TestCleanupRetriesUnreachableRemoteWithoutQuestion(t *testing.T) {
	project, root, path := managedFixture(t, taskOne)
	runGitTest(t, project, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "missing.git"))
	client, questions := closedTaskGateway(t)
	_ = worktrees.New(project).Cleanup(context.Background(), runningUnrelatedTask(client, root))
	if !exists(path) {
		t.Fatal("worktree was removed without checking the remote")
	}
	if asked := questions.asked(); len(asked) != 0 {
		t.Errorf("questions asked on %v for an unreachable remote", asked)
	}
}

// A resolution that fails after the worktree is removed is kept outside the
// removed worktree and retried by a later pass, including from a new process.
func TestCleanupRetriesQuestionResolutionAfterRemoval(t *testing.T) {
	ctx := context.Background()
	project, root, path := managedFixture(t, taskOne)
	commitFile(t, path, "local", "only here", "unpublished work")
	client, questions := closedTaskGateway(t)
	options := runningUnrelatedTask(client, root)
	if err := worktrees.New(project).Cleanup(ctx, options); err != nil {
		t.Fatal(err)
	}
	if asked := questions.asked(); len(asked) != 1 || asked[0] != taskOne {
		t.Fatalf("questions asked on %v, want one on %s", asked, taskOne)
	}

	// Publish without answering, then remove while the gateway is down.
	runGitTest(t, path, "push", "origin", "amux/"+taskOne)
	questions.mu.Lock()
	questions.failResolve = true
	questions.mu.Unlock()
	if err := worktrees.New(project).Cleanup(ctx, options); err == nil {
		t.Fatal("cleanup reported success although the question was not resolved")
	}
	if exists(path) {
		t.Fatal("published worktree was not removed")
	}
	if err := worktrees.New(project).Cleanup(ctx, options); err == nil {
		t.Fatal("later pass during the outage reported success")
	}
	if resolved := questions.resolutions(); len(resolved) != 0 {
		t.Fatalf("resolved during the outage: %v", resolved)
	}

	// A later pass from a fresh instance resolves exactly that question once.
	questions.mu.Lock()
	questions.failResolve = false
	questions.mu.Unlock()
	for pass := 0; pass < 2; pass++ {
		if err := worktrees.New(project).Cleanup(ctx, options); err != nil {
			t.Fatal(err)
		}
	}
	want := taskOne + "/" + questions.ids[0]
	if resolved := questions.resolutions(); len(resolved) != 1 || resolved[0] != want {
		t.Fatalf("resolved questions %v, want [%s]", resolved, want)
	}
	if asked := questions.asked(); len(asked) != 1 {
		t.Fatalf("questions asked after recovery: %v", asked)
	}
}

// A marker that cannot be read keeps the worktree, so the IDs it holds are not
// lost; once it is readable again, removal resolves exactly that question.
func TestCleanupKeepsWorktreeWhenQuestionMarkerIsUnreadable(t *testing.T) {
	ctx := context.Background()
	project, root, path := managedFixture(t, taskOne)
	commitFile(t, path, "local", "only here", "unpublished work")
	client, questions := closedTaskGateway(t)
	options := runningUnrelatedTask(client, root)
	if err := worktrees.New(project).Cleanup(ctx, options); err != nil {
		t.Fatal(err)
	}
	if asked := questions.asked(); len(asked) != 1 {
		t.Fatalf("questions asked: %v, want one", asked)
	}
	marker := strings.TrimSpace(runGitTest(t, path, "rev-parse", "--path-format=absolute", "--git-path", "amux-cleanup-question"))
	if err := os.Chmod(marker, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(marker, 0600) })
	if _, err := os.ReadFile(marker); err == nil {
		t.Skip("file permissions do not restrict this user")
	}

	runGitTest(t, path, "push", "origin", "amux/"+taskOne)
	if err := worktrees.New(project).Cleanup(ctx, options); err == nil {
		t.Fatal("cleanup reported success with an unreadable question marker")
	}
	if !exists(path) {
		t.Fatal("worktree was removed although its question marker could not be read")
	}
	if resolved := questions.resolutions(); len(resolved) != 0 {
		t.Fatalf("resolved with an unreadable marker: %v", resolved)
	}

	if err := os.Chmod(marker, 0600); err != nil {
		t.Fatal(err)
	}
	if err := worktrees.New(project).Cleanup(ctx, options); err != nil {
		t.Fatal(err)
	}
	if exists(path) {
		t.Fatal("worktree was kept after its marker became readable")
	}
	want := taskOne + "/" + questions.ids[0]
	if resolved := questions.resolutions(); len(resolved) != 1 || resolved[0] != want {
		t.Fatalf("resolved questions %v, want [%s]", resolved, want)
	}
	if asked := questions.asked(); len(asked) != 1 {
		t.Fatalf("questions asked: %v, want still one", asked)
	}
}
