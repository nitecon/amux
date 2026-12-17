package worktrees_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/identity/agent"
	"github.com/nitecon/amux/worktrees"
)

const taskOne = "11111111-1111-4111-8111-111111111111"
const taskTwo = "22222222-2222-4222-8222-222222222222"

func TestCleanupPreservesOpenTasksAndDescendantsUnderPressure(t *testing.T) {
	for _, status := range []string{"todo", "in_progress", "stalled", "user_review", "done"} {
		t.Run(status, func(t *testing.T) {
			project, root, path := managedFixture(t, taskOne)
			client := testGateway(t, func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/subtasks") {
					_ = json.NewEncoder(w).Encode([]storage.Task{{ID: taskTwo, ProjectIdent: "demo", Status: "todo"}})
					return
				}
				_ = json.NewEncoder(w).Encode(storage.Task{ID: taskOne, ProjectIdent: "demo", Status: status})
			})
			options := worktrees.CleanupOptions{Client: client, Root: root, Project: "demo", Slots: 1, ManagedCount: 2}
			if err := worktrees.New(project).Cleanup(context.Background(), options); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(path); err != nil {
				t.Fatalf("removed worktree for open task or descendant: %v", err)
			}
		})
	}
}

func TestReconcileCatchesTaskClosedWhileHostWasOffline(t *testing.T) {
	ctx := context.Background()
	project, root, path := managedFixture(t, taskOne)
	var status atomic.Value
	status.Store("todo")
	client := testGateway(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/projects/demo/tasks" {
			_, _ = w.Write([]byte("[]"))
			return
		}
		if strings.HasSuffix(r.URL.Path, "/subtasks") {
			_, _ = w.Write([]byte("[]"))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": taskOne, "project_ident": "demo", "title": "offline close", "status": status.Load()})
	})
	checkouts := worktrees.New(project)
	options := worktrees.CleanupOptions{Client: client, Root: root, Project: "demo"}
	if err := checkouts.Cleanup(ctx, options); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("open task worktree removed: %v", err)
	}
	status.Store("done") // the host reconnects after the gateway recorded completion
	if err := checkouts.Cleanup(ctx, options); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("closed task worktree remains: %v", err)
	}
}

func TestCleanupThresholdAndQuestionDeduplication(t *testing.T) {
	ctx := context.Background()
	project, root, path := managedFixture(t, taskOne)
	if err := os.WriteFile(filepath.Join(path, "local.txt"), []byte("unpublished"), 0600); err != nil {
		t.Fatal(err)
	}
	var questions atomic.Int32
	client := testGateway(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/projects/demo/tasks":
			_, _ = w.Write([]byte("[]"))
		case strings.HasSuffix(r.URL.Path, "/subtasks"):
			_, _ = w.Write([]byte("[]"))
		case r.URL.Path == "/v1/questions" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte("[]"))
		case strings.Contains(r.URL.Path, "/conversations/"):
			_ = json.NewEncoder(w).Encode(storage.Conversation{ID: taskTwo, ProjectIdent: "demo", TaskID: taskTwo})
		case strings.HasSuffix(r.URL.Path, "/questions") && r.Method == http.MethodPost:
			questions.Add(1)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{}`))
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"id": strings.TrimPrefix(strings.Split(r.URL.Path, "/tasks/")[1], "/questions"), "project_ident": "demo", "title": "completed task", "status": "done"})
		}
	})
	run := storage.WorkerRun{Project: "demo", ConversationID: taskTwo, Owner: agent.Origin{SessionID: "session", InstanceID: "instance"}}
	checkouts := worktrees.New(project)
	options := worktrees.CleanupOptions{Client: client, Root: root, Project: "demo", Slots: 1, ManagedCount: 2, Run: run}
	for i := 0; i < 2; i++ {
		if err := checkouts.Cleanup(ctx, options); err != nil {
			t.Fatal(err)
		}
	}
	if questions.Load() != 1 {
		t.Fatalf("cleanup questions=%d, want one for unchanged candidate set", questions.Load())
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("dirty candidate was removed: %v", err)
	}
}

func TestCleanupRetriesLockedWorktreesWithoutBlockingAnotherTask(t *testing.T) {
	ctx := context.Background()
	project, root, path := managedFixture(t, taskOne)
	var questions atomic.Int32
	client := testGateway(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/subtasks"), r.URL.Path == "/v1/questions":
			_, _ = w.Write([]byte("[]"))
		case strings.Contains(r.URL.Path, "/conversations/"):
			_ = json.NewEncoder(w).Encode(storage.Conversation{ID: taskTwo, TaskID: taskTwo})
		case strings.HasSuffix(r.URL.Path, "/questions"):
			questions.Add(1)
			_, _ = w.Write([]byte(`{}`))
		default:
			_ = json.NewEncoder(w).Encode(storage.Task{ID: taskOne, ProjectIdent: "demo", Status: "done"})
		}
	})
	options := worktrees.CleanupOptions{Client: client, Root: root, Project: "demo", Slots: 1, ManagedCount: 2,
		Run: storage.WorkerRun{Project: "demo", ConversationID: taskTwo, Owner: agent.Origin{SessionID: "session", InstanceID: "instance"}}}
	for _, lock := range []func() (*os.File, error){worktrees.New(path).LockCheckout, worktrees.New(path).LockCheckoutMutation} {
		lease, err := lock()
		if err != nil {
			t.Fatal(err)
		}
		err = worktrees.New(project).Cleanup(ctx, options)
		_ = lease.Close()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("locked worktree removed: %v", err)
		}
	}
	if questions.Load() != 0 {
		t.Fatal("transient cleanup lock blocked another task on a user decision")
	}
	if err := worktrees.New(project).Cleanup(ctx, options); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("unlocked completed worktree was not removed: %v", err)
	}
}

func TestCleanupRejectsDeletedRemoteDespiteStaleTrackingRef(t *testing.T) {
	ctx := context.Background()
	project, root, path := managedFixture(t, taskOne)
	remote := strings.TrimSpace(runGitTest(t, project, "remote", "get-url", "origin"))
	branch := "amux/" + taskOne
	runGitTest(t, remote, "update-ref", "-d", "refs/heads/"+branch)
	client := testGateway(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/subtasks") {
			_, _ = w.Write([]byte("[]"))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": taskOne, "project_ident": "demo", "title": "closed task", "status": "done"})
	})
	if err := worktrees.New(project).Cleanup(ctx, worktrees.CleanupOptions{Client: client, Root: root, Project: "demo"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("worktree with a deleted remote branch was removed: %v", err)
	}
}

func TestCompletedSourceRetiresBranchAfterVerifiedMerge(t *testing.T) {
	ctx := context.Background()
	project, root, path := managedFixture(t, taskOne)
	remote := strings.TrimSpace(runGitTest(t, project, "remote", "get-url", "origin"))
	branch := "amux/" + taskOne
	if err := os.WriteFile(filepath.Join(path, "file"), []byte("submitted"), 0600); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, path, "add", "file")
	runGitTest(t, path, "commit", "-m", "task submission")
	runGitTest(t, path, "push", "origin", branch)
	submitted := strings.TrimSpace(runGitTest(t, path, "rev-parse", "HEAD"))
	runGitTest(t, project, "checkout", "main")
	if err := os.WriteFile(filepath.Join(project, "file"), []byte("integrated"), 0600); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, project, "add", "file")
	runGitTest(t, project, "commit", "-m", "squash integration")
	runGitTest(t, project, "push", "origin", "main")
	merged := strings.TrimSpace(runGitTest(t, project, "rev-parse", "HEAD"))
	canonical := "github.com/example/demo"
	sshURL := "ssh://git@github.com/example/demo.git"
	runGitTest(t, project, "config", "url."+"file://"+remote+".insteadOf", sshURL)
	runGitTest(t, project, "remote", "set-url", "origin", sshURL)
	var taskLookups atomic.Int32
	var childStatus atomic.Value
	var retirementPending atomic.Bool
	var failFinish atomic.Bool
	childStatus.Store("todo")
	failFinish.Store(true)
	client := testGateway(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/task-branch-retirements"):
			if retirementPending.Load() {
				_ = json.NewEncoder(w).Encode([]storage.TaskBranchRetirement{{Project: "demo", TaskID: taskOne, Branch: branch, ExpectedCommit: submitted, State: "pending"}})
			} else {
				_, _ = w.Write([]byte("[]"))
			}
		case strings.HasSuffix(r.URL.Path, "/branch-retirement"):
			if r.Method == http.MethodPut {
				var request struct {
					Deleted *bool `json:"deleted"`
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err == nil {
					if request.Deleted == nil {
						retirementPending.Store(true)
						_ = json.NewEncoder(w).Encode(storage.TaskBranchRetirement{Project: "demo", TaskID: taskOne, Branch: branch, ExpectedCommit: submitted, State: "pending"})
						return
					}
					if *request.Deleted && failFinish.CompareAndSwap(true, false) {
						http.Error(w, "temporary finish failure", http.StatusInternalServerError)
						return
					}
					retirementPending.Store(false)
				}
				w.WriteHeader(http.StatusNoContent)
			}
		case r.URL.Path == "/v1/projects/demo/tasks":
			_ = json.NewEncoder(w).Encode([]storage.TaskSummary{{ID: taskOne, Title: "merged source", Status: "done"}})
		case strings.Contains(r.URL.Path, "/tasks/"+taskTwo+"/subtasks"):
			_, _ = w.Write([]byte("[]"))
		case strings.HasSuffix(r.URL.Path, "/subtasks"):
			_ = json.NewEncoder(w).Encode([]storage.Task{{ID: taskTwo, ProjectIdent: "demo", Title: "child", Status: childStatus.Load().(string)}})
		case strings.Contains(r.URL.Path, "/tasks/"+taskTwo):
			_ = json.NewEncoder(w).Encode(map[string]any{"id": taskTwo, "project_ident": "demo", "title": "child", "status": childStatus.Load()})
		case strings.HasSuffix(r.URL.Path, "/checkout-binding"):
			_ = json.NewEncoder(w).Encode(storage.TaskCheckoutBinding{Repository: canonical, Remote: "origin", Branch: branch, Prefix: "amux/", DefaultBranch: "main", Published: true})
		default:
			taskLookups.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": taskOne, "project_ident": "demo", "title": "merged source", "status": "done", "merged_commit": merged,
				"submission": storage.TaskSubmission{Commit: submitted, Branch: branch, Target: "main", Remote: "origin"}})
		}
	})
	checkouts := worktrees.New(project)
	options := worktrees.CleanupOptions{Client: client, Root: root, Project: "demo", RetireBranches: true}
	if err := checkouts.Cleanup(ctx, options); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("parent worktree removed while a child was open: %v", err)
	}
	if tip := strings.TrimSpace(runGitTest(t, project, "ls-remote", "--refs", "origin", "refs/heads/"+branch)); tip == "" {
		t.Fatal("parent branch retired while a child was open")
	}
	childStatus.Store("done")
	// Git deletion can succeed before the durable completion response is
	// observed; the next host pass must find the pending row with only main
	// left on origin and finalize idempotently.
	if err := checkouts.Cleanup(ctx, options); err == nil {
		t.Fatal("injected retirement finish failure was not observed")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("completed worktree remains: %v", err)
	}
	if tip := strings.TrimSpace(runGitTest(t, project, "ls-remote", "--refs", "origin", "refs/heads/"+branch)); tip != "" {
		t.Fatalf("completed task branch was not retired: %s", tip)
	}
	if !retirementPending.Load() {
		t.Fatal("fixture did not retain pending retirement after uncertain finish")
	}
	if err := checkouts.Cleanup(ctx, options); err != nil {
		t.Fatal(err)
	}
	if retirementPending.Load() {
		t.Fatal("pending retirement was not recovered after the remote branch disappeared")
	}
	if taskLookups.Load() < 2 {
		t.Fatalf("task completion was not rechecked under locks: lookups=%d", taskLookups.Load())
	}
}

func managedFixture(t *testing.T, task string) (checkout, root, path string) {
	t.Helper()
	if os.Getenv("AMUX_INTEGRATION") != "1" {
		t.Skip("set AMUX_INTEGRATION=1 to exercise real Git cleanup")
	}
	base := t.TempDir()
	remote := filepath.Join(base, "remote.git")
	checkout = filepath.Join(base, "checkout")
	root = filepath.Join(base, "worktrees")
	path = filepath.Join(root, "demo", task)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, base, "init", "--bare", remote)
	runGitTest(t, base, "clone", remote, checkout)
	runGitTest(t, checkout, "checkout", "-b", "main")
	runGitTest(t, checkout, "config", "user.name", "Test")
	runGitTest(t, checkout, "config", "user.email", "test@example.invalid")
	if err := os.WriteFile(filepath.Join(checkout, "file"), []byte("ok"), 0600); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, checkout, "add", "file")
	runGitTest(t, checkout, "commit", "-m", "initial")
	runGitTest(t, checkout, "push", "--set-upstream", "origin", "main")
	runGitTest(t, remote, "symbolic-ref", "HEAD", "refs/heads/main")
	branch := "amux/" + task
	runGitTest(t, checkout, "worktree", "add", "-b", branch, path, "main")
	runGitTest(t, path, "push", "--set-upstream", "origin", branch)
	gitDir := runGitTest(t, path, "rev-parse", "--absolute-git-dir")
	if err := os.WriteFile(filepath.Join(strings.TrimSpace(gitDir), "amux-managed-worktree"), []byte("managed\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return checkout, root, path
}

func testGateway(t *testing.T, handler http.HandlerFunc) *gatewayclient.Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client, err := gatewayclient.New(server.URL, "test-key", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func runGitTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, output)
	}
	return string(output)
}

func TestCleanupRemovesUnpublishedReviewAtRequiredCommit(t *testing.T) {
	ctx := context.Background()
	project, root, path := managedFixture(t, taskOne)
	branch := "amux/" + taskOne
	// Model a review checkout that was never published: no remote branch.
	runGitTest(t, project, "push", "origin", ":"+branch)
	required := strings.TrimSpace(runGitTest(t, project, "rev-parse", "main"))
	remote := strings.TrimSpace(runGitTest(t, project, "remote", "get-url", "origin"))
	canonical, sshURL := "github.com/example/demo", "ssh://git@github.com/example/demo.git"
	runGitTest(t, project, "config", "url.file://"+remote+".insteadOf", sshURL)
	runGitTest(t, project, "remote", "set-url", "origin", sshURL)
	var requiredCommit atomic.Value
	requiredCommit.Store("0000000000000000000000000000000000000000")
	client := testGateway(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/projects/demo/tasks", strings.HasSuffix(r.URL.Path, "/subtasks"), strings.HasSuffix(r.URL.Path, "/task-branch-retirements"):
			_, _ = w.Write([]byte("[]"))
		case strings.HasSuffix(r.URL.Path, "/checkout-binding"):
			_ = json.NewEncoder(w).Encode(storage.TaskCheckoutBinding{Repository: canonical, Remote: "origin", Branch: branch, Prefix: "amux/", DefaultBranch: "main",
				Published: true, BaseBranch: "main", RequiredCommit: requiredCommit.Load().(string), IntegrationTarget: "main"})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"id": taskOne, "project_ident": "demo", "title": "review", "status": "done"})
		}
	})
	checkouts := worktrees.New(project)
	options := worktrees.CleanupOptions{Client: client, Root: root, Project: "demo"}
	if err := checkouts.Cleanup(ctx, options); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("worktree away from its required commit was removed: %v", err)
	}
	requiredCommit.Store(required)
	if err := checkouts.Cleanup(ctx, options); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("unpublished review worktree remains: %v", err)
	}
}

func TestCleanupRemovesUnpublishedIntegrationEvaluationAheadOfRequiredCommit(t *testing.T) {
	ctx := context.Background()
	project, root, path := managedFixture(t, taskOne)
	branch := "amux/" + taskOne
	runGitTest(t, project, "push", "origin", ":"+branch)
	required := strings.TrimSpace(runGitTest(t, project, "rev-parse", "main"))
	// The evaluation started at a base branch tip beyond the commit it evaluates.
	runGitTest(t, project, "commit", "--allow-empty", "-m", "later")
	runGitTest(t, project, "push", "origin", "main")
	runGitTest(t, path, "merge", "--ff-only", "main")
	remote := strings.TrimSpace(runGitTest(t, project, "remote", "get-url", "origin"))
	canonical, sshURL := "github.com/example/demo", "ssh://git@github.com/example/demo.git"
	runGitTest(t, project, "config", "url.file://"+remote+".insteadOf", sshURL)
	runGitTest(t, project, "remote", "set-url", "origin", sshURL)
	var evaluation atomic.Bool
	client := testGateway(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/projects/demo/tasks", strings.HasSuffix(r.URL.Path, "/subtasks"), strings.HasSuffix(r.URL.Path, "/task-branch-retirements"):
			_, _ = w.Write([]byte("[]"))
		case strings.HasSuffix(r.URL.Path, "/checkout-binding"):
			_ = json.NewEncoder(w).Encode(storage.TaskCheckoutBinding{Repository: canonical, Remote: "origin", Branch: branch, Prefix: "amux/", DefaultBranch: "main",
				Published: true, BaseBranch: "main", RequiredCommit: required, IntegrationTarget: "main"})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"id": taskOne, "project_ident": "demo", "title": "review", "status": "done", "integration_evaluation": evaluation.Load()})
		}
	})
	checkouts := worktrees.New(project)
	options := worktrees.CleanupOptions{Client: client, Root: root, Project: "demo"}
	if err := checkouts.Cleanup(ctx, options); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("review worktree away from its required commit was removed: %v", err)
	}
	evaluation.Store(true)
	if err := checkouts.Cleanup(ctx, options); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("unpublished integration evaluation worktree remains: %v", err)
	}
}
