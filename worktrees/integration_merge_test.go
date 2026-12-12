package worktrees

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestIntegrationCheckoutStartsOnUnfinishedTargetMerge(t *testing.T) {
	ctx := t.Context()
	origin, directory, peer := t.TempDir(), t.TempDir(), t.TempDir()
	commit := []string{"-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit"}
	fixtureGit(t, origin, "init", "--bare", "--initial-branch=main")
	fixtureGit(t, directory, "init", "--initial-branch=main")
	fixtureGit(t, directory, "remote", "add", "origin", origin)
	if err := os.WriteFile(filepath.Join(directory, "tracked"), []byte("base\n"), 0600); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, directory, "add", "tracked")
	fixtureGit(t, directory, append(commit, "-m", "base")...)
	fixtureGit(t, directory, "push", "origin", "main")
	path, err := TaskWorktreePath(t.TempDir(), "demo", uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	request := TaskCheckoutRequest{Path: path, Branch: "amux/" + filepath.Base(path), BaseBranch: "main"}
	lease, err := New(directory).EnsureTaskCheckout(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	lease.Close()
	if err = os.WriteFile(filepath.Join(path, "tracked"), []byte("task\n"), 0600); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, path, append(commit, "-am", "task")...)
	fixtureGit(t, path, "push", "origin", request.Branch)
	submitted, err := gitValue(ctx, path, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	// The target moves with a conflicting change, and submit_work's merge of
	// it stops on the conflict for the agent to resolve.
	fixtureGit(t, peer, "clone", origin, ".")
	if err = os.WriteFile(filepath.Join(peer, "tracked"), []byte("target\n"), 0600); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, peer, append(commit, "-am", "target")...)
	fixtureGit(t, peer, "push", "origin", "main")
	fixtureGit(t, path, "fetch", "origin", "main")
	merge := exec.CommandContext(ctx, "git", "merge", "--no-edit", "origin/main")
	merge.Dir = path
	if out, e := merge.CombinedOutput(); e == nil {
		t.Fatalf("fixture merge did not conflict: %s", out)
	}
	conflicted, err := os.ReadFile(filepath.Join(path, "tracked"))
	if err != nil {
		t.Fatal(err)
	}
	request.Published, request.OwnedFollowUp = true, true
	if _, err = New(directory).EnsureTaskCheckout(ctx, request); err == nil || !strings.Contains(err.Error(), "unresolved") {
		t.Fatalf("unfinished merge accepted outside integration: %v", err)
	}
	integration := request
	integration.IntegrationCommit, integration.IntegrationTarget = submitted, "main"
	lease, err = New(directory).EnsureTaskCheckout(ctx, integration)
	if err != nil {
		t.Fatalf("integration session stranded on its target merge: %v", err)
	}
	lease.Close()
	if _, err = gitValue(ctx, path, "rev-parse", "--verify", "MERGE_HEAD"); err != nil {
		t.Fatalf("merge state was not preserved: %v", err)
	}
	if working, e := os.ReadFile(filepath.Join(path, "tracked")); e != nil || string(working) != string(conflicted) {
		t.Fatalf("conflicted work changed: %q %v", working, e)
	}
	// A merge of anything other than the integration target is still refused.
	fixtureGit(t, peer, "checkout", "-b", "side")
	fixtureGit(t, peer, append(commit, "--allow-empty", "-m", "side")...)
	fixtureGit(t, peer, "push", "origin", "side")
	fixtureGit(t, path, "fetch", "origin", "side")
	side, err := gitValue(ctx, path, "rev-parse", "origin/side")
	if err != nil {
		t.Fatal(err)
	}
	mergeHead, err := gitValue(ctx, path, "rev-parse", "--path-format=absolute", "--git-path", "MERGE_HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(mergeHead, []byte(side+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = New(directory).EnsureTaskCheckout(ctx, integration); err == nil || !strings.Contains(err.Error(), "unresolved") {
		t.Fatalf("foreign merge accepted: %v", err)
	}
}
