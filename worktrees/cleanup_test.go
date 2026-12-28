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
	"testing"

	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/worktrees"
)

const taskOne = "11111111-1111-4111-8111-111111111111"
const taskTwo = "22222222-2222-4222-8222-222222222222"

func statusGateway(t *testing.T, statuses map[string]string) *gatewayclient.Client {
	return testGateway(t, func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimPrefix(r.URL.Path, "/v1/projects/demo/tasks/")
		_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "project_ident": "demo", "title": "task", "status": statuses[id]})
	})
}

func TestCleanupSavesWorkToOriginAndRemovesIdleWorktrees(t *testing.T) {
	branch := "amux/" + taskOne
	tests := []struct {
		name   string
		status string
		// prepare shapes the worktree after the fixture pushed its branch.
		prepare func(t *testing.T, project, path string) (release func())
		// wantRemoved is whether the worktree and its local branch are gone.
		wantRemoved bool
		// wantOrigin is the file origin's task branch must hold, "-" for a
		// deleted branch and "" for a branch left at its base.
		wantOrigin string
		// wantSide is a file that must be on a second origin branch of the task.
		wantSide string
	}{
		{name: "clean worktree of an open task", status: "in_progress", wantRemoved: true},
		{name: "uncommitted work is committed and pushed", status: "in_progress", prepare: func(t *testing.T, project, path string) func() {
			if err := os.WriteFile(filepath.Join(path, "draft.txt"), []byte("draft"), 0600); err != nil {
				t.Fatal(err)
			}
			return nil
		}, wantRemoved: true, wantOrigin: "draft.txt"},
		{name: "local commit is pushed", status: "todo", prepare: func(t *testing.T, project, path string) func() {
			if err := os.WriteFile(filepath.Join(path, "done.txt"), []byte("done"), 0600); err != nil {
				t.Fatal(err)
			}
			runGitTest(t, path, "add", "done.txt")
			runGitTest(t, path, "commit", "-m", "task work")
			return nil
		}, wantRemoved: true, wantOrigin: "done.txt"},
		{name: "finished task on the default branch loses its branch", status: "done", prepare: func(t *testing.T, project, path string) func() {
			runGitTest(t, path, "commit", "--allow-empty", "-m", "task work")
			runGitTest(t, path, "push", "origin", "HEAD:main")
			return nil
		}, wantRemoved: true, wantOrigin: "-"},
		{name: "finished task with unmerged work keeps its branch", status: "done", prepare: func(t *testing.T, project, path string) func() {
			if err := os.WriteFile(filepath.Join(path, "late.txt"), []byte("late"), 0600); err != nil {
				t.Fatal(err)
			}
			return nil
		}, wantRemoved: true, wantOrigin: "late.txt"},
		{name: "worktree of a running agent is kept", status: "in_progress", prepare: func(t *testing.T, project, path string) func() {
			lease, err := worktrees.New(path).LockCheckout()
			if err != nil {
				t.Fatal(err)
			}
			return func() { _ = lease.Close() }
		}},
		{name: "work that diverged from origin goes to a branch beside it", status: "in_progress", prepare: func(t *testing.T, project, path string) func() {
			runGitTest(t, project, "commit", "--allow-empty", "-m", "elsewhere")
			runGitTest(t, project, "push", "origin", "HEAD:"+branch)
			if err := os.WriteFile(filepath.Join(path, "side.txt"), []byte("side"), 0600); err != nil {
				t.Fatal(err)
			}
			return nil
		}, wantRemoved: true, wantSide: "side.txt"},
		{name: "worktree behind origin has nothing to save", status: "in_progress", prepare: func(t *testing.T, project, path string) func() {
			runGitTest(t, project, "checkout", "-b", "ahead", branch)
			if err := os.WriteFile(filepath.Join(project, "ahead.txt"), []byte("ahead"), 0600); err != nil {
				t.Fatal(err)
			}
			runGitTest(t, project, "add", "ahead.txt")
			runGitTest(t, project, "commit", "-m", "ahead")
			runGitTest(t, project, "push", "origin", "ahead:"+branch)
			runGitTest(t, project, "checkout", "main")
			return nil
		}, wantRemoved: true, wantOrigin: "ahead.txt"},
		{name: "unfinished merge is aborted and the work before it saved", status: "in_progress", prepare: func(t *testing.T, project, path string) func() {
			for directory, body := range map[string]string{project: "main side", path: "task side"} {
				if err := os.WriteFile(filepath.Join(directory, "file"), []byte(body), 0600); err != nil {
					t.Fatal(err)
				}
				runGitTest(t, directory, "commit", "-am", body)
			}
			if err := os.WriteFile(filepath.Join(path, "kept.txt"), []byte("kept"), 0600); err != nil {
				t.Fatal(err)
			}
			runGitTest(t, path, "add", "kept.txt")
			runGitTest(t, path, "commit", "-m", "kept")
			_ = exec.Command("git", "-C", path, "merge", "main").Run()
			return nil
		}, wantRemoved: true, wantOrigin: "kept.txt"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			project, root, path := managedFixture(t, taskOne)
			if tt.prepare != nil {
				if release := tt.prepare(t, project, path); release != nil {
					defer release()
				}
			}
			options := worktrees.CleanupOptions{Client: statusGateway(t, map[string]string{taskOne: tt.status}), Root: root, Project: "demo"}
			_ = worktrees.New(project).Cleanup(context.Background(), options)
			_, statErr := os.Stat(path)
			local := exec.Command("git", "-C", project, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch).Run() == nil
			if removed := os.IsNotExist(statErr); removed != tt.wantRemoved || local == tt.wantRemoved {
				t.Fatalf("worktree and local branch\n Recv: removed=%v local branch=%v\n Want removed=%v local branch=%v", removed, local, tt.wantRemoved, !tt.wantRemoved)
			}
			if !tt.wantRemoved {
				return
			}
			origin := "-"
			if strings.TrimSpace(runGitTest(t, project, "ls-remote", "--heads", "origin", branch)) != "" {
				runGitTest(t, project, "fetch", "origin", branch)
				origin = ""
				if tt.wantOrigin != "" && tt.wantOrigin != "-" && strings.Contains(runGitTest(t, project, "ls-tree", "-r", "--name-only", "FETCH_HEAD"), tt.wantOrigin) {
					origin = tt.wantOrigin
				}
			}
			if origin != tt.wantOrigin {
				t.Errorf("origin task branch\n Recv: %#v\n Want %#v", origin, tt.wantOrigin)
			}
			if tt.wantSide != "" {
				side := ""
				for _, line := range strings.Split(runGitTest(t, project, "ls-remote", "--heads", "origin", branch+"-*"), "\n") {
					if _, ref, ok := strings.Cut(line, "\t"); ok {
						runGitTest(t, project, "fetch", "origin", ref)
						side = runGitTest(t, project, "ls-tree", "-r", "--name-only", "FETCH_HEAD")
					}
				}
				if !strings.Contains(side, tt.wantSide) {
					t.Errorf("origin branch beside the task branch\n Recv: %#v\n Want it to hold %#v", side, tt.wantSide)
				}
			}
		})
	}
}

func TestCleanupDeletesOriginBranchesOfFinishedTasks(t *testing.T) {
	tests := []struct {
		name        string
		status      string
		merged      bool
		branches    bool
		wantDeleted bool
	}{
		{name: "finished and merged", status: "done", merged: true, branches: true, wantDeleted: true},
		{name: "finished but not merged", status: "done", branches: true},
		{name: "open task", status: "in_progress", merged: true, branches: true},
		{name: "run hooks leave origin branches alone", status: "done", merged: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			project, root, _ := managedFixture(t, taskOne)
			branch := "amux/" + taskTwo
			runGitTest(t, project, "checkout", "-b", branch)
			runGitTest(t, project, "commit", "--allow-empty", "-m", "task two")
			runGitTest(t, project, "push", "origin", branch)
			if tt.merged {
				runGitTest(t, project, "push", "origin", branch+":main")
			}
			runGitTest(t, project, "checkout", "main")
			options := worktrees.CleanupOptions{Client: statusGateway(t, map[string]string{taskOne: "in_progress", taskTwo: tt.status}),
				Root: root, Project: "demo", Branches: tt.branches}
			if err := worktrees.New(project).Cleanup(context.Background(), options); err != nil {
				t.Fatal(err)
			}
			deleted := strings.TrimSpace(runGitTest(t, project, "ls-remote", "--heads", "origin", branch)) == ""
			if deleted != tt.wantDeleted {
				t.Errorf("origin branch of the %s task deleted\n Recv: %#v\n Want %#v", tt.status, deleted, tt.wantDeleted)
			}
			// Origin held the local branch's commit in every case, so the periodic
			// pass drops the local copy.
			local := exec.Command("git", "-C", project, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch).Run() == nil
			if local == tt.branches {
				t.Errorf("local branch kept\n Recv: %#v\n Want %#v", local, !tt.branches)
			}
		})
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
