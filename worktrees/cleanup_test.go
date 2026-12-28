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

func TestCleanupPreservesOpenTasksAndDescendants(t *testing.T) {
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
			options := worktrees.CleanupOptions{Client: client, Root: root, Project: "demo"}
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

func TestCleanupKeepsUnpublishedWorkWithoutAskingATask(t *testing.T) {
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
	options := worktrees.CleanupOptions{Client: client, Root: root, Project: "demo", Run: run}
	for i := 0; i < 2; i++ {
		if err := checkouts.Cleanup(ctx, options); err != nil {
			t.Fatal(err)
		}
	}
	if questions.Load() != 0 {
		t.Fatalf("cleanup asked a task about another task's worktree\n Recv: %d questions\n Want 0", questions.Load())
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
	options := worktrees.CleanupOptions{Client: client, Root: root, Project: "demo",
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

func TestCleanupRemovesWorktreeWithoutRemoteBranchOnlyWhenHeadIsOnRemoteTarget(t *testing.T) {
	tests := []struct {
		name string
		// prepare shapes the checkout and worktree after the remote task
		// branch was created by the fixture.
		prepare     func(t *testing.T, project, path, branch string)
		wantRemoved bool
	}{
		{name: "head at remote base tip", prepare: func(t *testing.T, project, path, branch string) {
			runGitTest(t, project, "push", "origin", ":"+branch)
		}, wantRemoved: true},
		{name: "head fast-forwarded to later remote base tip", prepare: func(t *testing.T, project, path, branch string) {
			runGitTest(t, project, "push", "origin", ":"+branch)
			runGitTest(t, project, "commit", "--allow-empty", "-m", "later")
			runGitTest(t, project, "push", "origin", "main")
			runGitTest(t, path, "merge", "--ff-only", "main")
		}, wantRemoved: true},
		{name: "head behind remote base tip", prepare: func(t *testing.T, project, path, branch string) {
			runGitTest(t, project, "push", "origin", ":"+branch)
			runGitTest(t, project, "commit", "--allow-empty", "-m", "later")
			runGitTest(t, project, "push", "origin", "main")
		}, wantRemoved: true},
		{name: "task commit pushed to the default branch only", prepare: func(t *testing.T, project, path, branch string) {
			runGitTest(t, path, "commit", "--allow-empty", "-m", "task work")
			runGitTest(t, path, "push", "origin", "HEAD:main")
		}, wantRemoved: true},
		{name: "local commit beside the remote task branch", prepare: func(t *testing.T, project, path, branch string) {
			runGitTest(t, path, "commit", "--allow-empty", "-m", "local only")
		}, wantRemoved: false},
		{name: "local commit never pushed", prepare: func(t *testing.T, project, path, branch string) {
			runGitTest(t, project, "push", "origin", ":"+branch)
			runGitTest(t, path, "commit", "--allow-empty", "-m", "local only")
		}, wantRemoved: false},
		{name: "pushed commit whose remote branch was deleted", prepare: func(t *testing.T, project, path, branch string) {
			runGitTest(t, path, "commit", "--allow-empty", "-m", "task work")
			runGitTest(t, path, "push", "origin", branch)
			runGitTest(t, project, "push", "origin", ":"+branch)
		}, wantRemoved: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			project, root, path := managedFixture(t, taskOne)
			branch := "amux/" + taskOne
			tt.prepare(t, project, path, branch)
			remote := strings.TrimSpace(runGitTest(t, project, "remote", "get-url", "origin"))
			canonical, sshURL := "github.com/example/demo", "ssh://git@github.com/example/demo.git"
			runGitTest(t, project, "config", "url.file://"+remote+".insteadOf", sshURL)
			runGitTest(t, project, "remote", "set-url", "origin", sshURL)
			client := testGateway(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/v1/projects/demo/tasks", strings.HasSuffix(r.URL.Path, "/subtasks"):
					_, _ = w.Write([]byte("[]"))
				case strings.HasSuffix(r.URL.Path, "/checkout-binding"):
					_ = json.NewEncoder(w).Encode(storage.TaskCheckoutBinding{Repository: canonical, Remote: "origin", Branch: branch, Prefix: "amux/", DefaultBranch: "main",
						Published: true, BaseBranch: "main"})
				default:
					_ = json.NewEncoder(w).Encode(map[string]any{"id": taskOne, "project_ident": "demo", "title": "review", "status": "done"})
				}
			})
			options := worktrees.CleanupOptions{Client: client, Root: root, Project: "demo"}
			if err := worktrees.New(project).Cleanup(context.Background(), options); err != nil {
				t.Fatal(err)
			}
			_, err := os.Stat(path)
			if got := os.IsNotExist(err); got != tt.wantRemoved {
				t.Errorf("Cleanup(%s) removed worktree\n Recv: %#v\n Want %#v (stat error: %v)", tt.name, got, tt.wantRemoved, err)
			}
		})
	}
}
