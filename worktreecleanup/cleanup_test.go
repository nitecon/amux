package worktreecleanup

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

	"github.com/nitecon/amux/gatewayclient"
	"github.com/nitecon/amux/identity/agent"
	"github.com/nitecon/amux/storage"
)

const taskOne = "11111111-1111-4111-8111-111111111111"
const taskTwo = "22222222-2222-4222-8222-222222222222"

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
	runner := Runner{Client: client, Root: root, Project: "demo", Checkout: project}
	if err := runner.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("open task worktree removed: %v", err)
	}
	status.Store("done") // the host reconnects after the gateway recorded completion
	if err := runner.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("closed task worktree remains: %v", err)
	}
}

func TestCleanupThresholdAndQuestionDeduplication(t *testing.T) {
	ctx := context.Background()
	project, root, path := managedFixture(t, taskOne)
	if got := pressureReached(1, 1); got {
		t.Fatal("pressure fired below the two-times-slots threshold")
	}
	if got := pressureReached(2, 1); !got {
		t.Fatal("pressure did not fire at exactly twice the slots")
	}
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
			_ = json.NewEncoder(w).Encode(map[string]any{"id": strings.TrimPrefix(strings.Split(r.URL.Path, "/tasks/")[1], "/questions"), "project_ident": "demo", "title": "occupied task", "status": "in_progress"})
		}
	})
	run := storage.WorkerRun{Project: "demo", ConversationID: taskTwo, Owner: agent.Origin{SessionID: "session", InstanceID: "instance"}}
	runner := Runner{Client: client, Root: root, Project: "demo", Checkout: project, Slots: 1, ManagedCount: 2, Run: run}
	for i := 0; i < 2; i++ {
		if err := runner.Reconcile(ctx); err != nil {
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

func TestRecoverableRejectsDeletedRemoteDespiteStaleTrackingRef(t *testing.T) {
	base := t.TempDir()
	remote := filepath.Join(base, "remote.git")
	checkout := filepath.Join(base, "checkout")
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
	runGitTest(t, remote, "update-ref", "-d", "refs/heads/main")
	client := testGateway(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{}`)) })
	runner := Runner{Client: client, Project: "demo"}
	if err := runner.recoverable(context.Background(), checkout, storage.Task{ID: taskOne, ProjectIdent: "demo", Status: "todo"}); err == nil {
		t.Fatal("stale origin/main ref was accepted after remote branch deletion")
	}
}

func TestBranchRetirementUsesCompletedSourceRecord(t *testing.T) {
	source := storage.Task{Status: "done", MergedCommit: strings.Repeat("a", 40), Submission: &storage.TaskSubmission{Commit: strings.Repeat("b", 40), Branch: "amux/" + taskOne}}
	if source.IntegrationEvaluation || !eligibleForBranchRetirement(source) {
		t.Fatal("completed source task with recorded integration was gated on evaluator identity")
	}
	evaluator := storage.Task{Status: "done", IntegrationEvaluation: true}
	if eligibleForBranchRetirement(evaluator) {
		t.Fatal("evaluator task without the source merge record was eligible for branch retirement")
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
	childStatus.Store("todo")
	client := testGateway(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/projects/demo/tasks":
			_ = json.NewEncoder(w).Encode([]storage.TaskSummary{{ID: taskOne, Title: "merged source", Status: "done"}})
		case strings.Contains(r.URL.Path, "/tasks/"+taskTwo+"/subtasks"):
			_, _ = w.Write([]byte("[]"))
		case strings.HasSuffix(r.URL.Path, "/subtasks"):
			_ = json.NewEncoder(w).Encode([]storage.Task{{ID: taskTwo, ProjectIdent: "demo", Title: "child", Status: childStatus.Load().(string)}})
		case strings.Contains(r.URL.Path, "/tasks/"+taskTwo):
			_ = json.NewEncoder(w).Encode(map[string]any{"id": taskTwo, "project_ident": "demo", "title": "child", "status": childStatus.Load()})
		case strings.HasSuffix(r.URL.Path, "/checkout-binding"):
			_ = json.NewEncoder(w).Encode(storage.TaskCheckoutBinding{Repository: canonical, Remote: canonical, Branch: branch, Prefix: "amux/", DefaultBranch: "main", Published: true})
		default:
			taskLookups.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": taskOne, "project_ident": "demo", "title": "merged source", "status": "done", "merged_commit": merged,
				"submission": storage.TaskSubmission{Commit: submitted, Branch: branch, Target: "main", Remote: canonical}})
		}
	})
	runner := Runner{Client: client, Root: root, Project: "demo", Checkout: project, RetireBranches: true}
	if err := runner.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("parent worktree removed while a child was open: %v", err)
	}
	if tip := strings.TrimSpace(runGitTest(t, project, "ls-remote", "--refs", "origin", "refs/heads/"+branch)); tip == "" {
		t.Fatal("parent branch retired while a child was open")
	}
	childStatus.Store("done")
	if err := runner.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("completed worktree remains: %v", err)
	}
	if tip := strings.TrimSpace(runGitTest(t, project, "ls-remote", "--refs", "origin", "refs/heads/"+branch)); tip != "" {
		t.Fatalf("completed task branch was not retired: %s", tip)
	}
	if taskLookups.Load() < 2 {
		t.Fatalf("task completion was not rechecked under locks: lookups=%d", taskLookups.Load())
	}
}

func managedFixture(t *testing.T, task string) (checkout, root, path string) {
	t.Helper()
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
