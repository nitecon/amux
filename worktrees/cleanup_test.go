package worktrees_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/identity/agent"
	"github.com/nitecon/amux/storage"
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

func TestCleanupNamesStalledWorktreeAndFinishesTheRest(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the injected Git wrapper is a POSIX shell script")
	}
	const hang, fatal = "exec sleep 60", "echo fatal: injected >&2; exit 128"
	for _, stall := range []struct{ name, match, action, operation string }{
		{"ls-files", "ls-files ", hang, "git ls-files"},                                // slow walk of a large ignored target/ directory
		{"ls-remote", "ls-remote ", hang, "git ls-remote"},                             // unreachable remote while checking recovery
		{"fetch", "fetch ", hang, "git fetch"},                                         // stalled transfer while checking recovery
		{"config", "config --get branch.", hang, "git config --get branch."},           // stalled upstream read
		{"merge-base", "merge-base ", hang, "git merge-base --is-ancestor"},            // stalled ancestry check
		{"merge-base-fatal", "merge-base ", fatal, "git merge-base --is-ancestor"},     // ancestry check that cannot run
		{"rev-parse", "--absolute-git-dir ", hang, "git rev-parse --absolute-git-dir"}, // identification of the managed worktree
	} {
		t.Run(stall.name, func(t *testing.T) {
			// Long enough for healthy Git on loaded CI; the stall never finishes.
			restore := worktrees.SetWorktreeTimeoutForTest(5 * time.Second)
			defer restore()
			const count = 12
			project, root, first := managedFixture(t, taskOne)
			paths := []string{first}
			for i := 1; i < count; i++ {
				task := fmt.Sprintf("%08d-1111-4111-8111-111111111111", i)
				path := filepath.Join(root, "demo", task)
				runGitTest(t, project, "worktree", "add", "-b", "amux/"+task, path, "main")
				runGitTest(t, path, "push", "--set-upstream", "origin", "amux/"+task)
				gitDir := strings.TrimSpace(runGitTest(t, path, "rev-parse", "--absolute-git-dir"))
				if err := os.WriteFile(filepath.Join(gitDir, "amux-managed-worktree"), []byte("managed\n"), 0600); err != nil {
					t.Fatal(err)
				}
				paths = append(paths, path)
			}
			stalled := paths[1] // sorts before most others, so a pass-wide stall would starve them
			slowGit(t, stalled, stall.match, stall.action)
			client := testGateway(t, func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/subtasks") {
					_, _ = w.Write([]byte("[]"))
					return
				}
				id := strings.Split(r.URL.Path, "/tasks/")[1]
				_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "project_ident": "demo", "title": "closed", "status": "done"})
			})
			// A pass-wide budget: the stalled worktree must not consume it.
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			err := worktrees.New(project).Cleanup(ctx, worktrees.CleanupOptions{Client: client, Root: root, Project: "demo"})
			if err == nil || !strings.Contains(err.Error(), stalled) || !strings.Contains(err.Error(), stall.operation) {
				t.Fatalf("cleanup error does not name the stalled worktree and %s: %v", stall.operation, err)
			}
			if strings.Count(err.Error(), "\n") > 0 {
				t.Fatalf("cleanup reported failures beyond the stalled worktree: %v", err)
			}
			for _, path := range paths {
				_, statErr := os.Stat(path)
				if path == stalled && statErr != nil {
					t.Fatalf("stalled worktree removed: %v", statErr)
				}
				if path != stalled && !os.IsNotExist(statErr) {
					t.Fatalf("completed worktree %s was not reconciled: %v", path, statErr)
				}
			}
		})
	}
}

// slowGit puts a git wrapper first on PATH that runs action instead of Git for
// calls in one worktree whose arguments contain match.
func slowGit(t *testing.T, directory, match, action string) {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	script := fmt.Sprintf(`#!/bin/sh
case " $* " in *" %s "*"%s"*) %s;; esac
exec %q "$@"
`, directory, match, action, real)
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}
