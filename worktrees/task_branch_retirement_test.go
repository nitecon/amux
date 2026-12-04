package worktrees

import (
	"errors"
	"testing"
)

func TestDeleteTaskRemoteBranchChecksExactTipAndDefault(t *testing.T) {
	ctx := t.Context()
	origin, directory := t.TempDir(), t.TempDir()
	fixtureGit(t, origin, "init", "--bare", "--initial-branch=main")
	fixtureGit(t, directory, "init", "--initial-branch=main")
	fixtureGit(t, directory, "remote", "add", "origin", origin)
	fixtureGit(t, directory, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-m", "approved")
	fixtureGit(t, directory, "push", "origin", "main")
	first, err := gitValue(ctx, directory, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	branch := "amux/task"
	fixtureGit(t, directory, "checkout", "-b", branch)
	fixtureGit(t, directory, "push", "origin", branch)
	fixtureGit(t, directory, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-m", "later")
	fixtureGit(t, directory, "push", "origin", branch)
	later, err := gitValue(ctx, directory, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if err := New(directory).DeleteTaskRemoteBranch(ctx, branch, first); !errors.Is(err, ErrTaskBranchMoved) {
		t.Fatalf("moved branch response = %v", err)
	}
	tip, err := remoteBranchTip(ctx, directory, branch)
	if err != nil || tip != later {
		t.Fatalf("moved branch = %s, want %s, error %v", tip, later, err)
	}
	if err := New(directory).DeleteTaskRemoteBranch(ctx, "main", first); err == nil {
		t.Fatal("refused to preserve default branch")
	}
	for range 2 {
		if err := New(directory).DeleteTaskRemoteBranch(ctx, branch, later); err != nil {
			t.Fatal(err)
		}
	}
	tip, err = remoteBranchTip(ctx, directory, branch)
	if err != nil || tip != "" {
		t.Fatalf("retired branch remains: %s %v", tip, err)
	}
	if tip, err := remoteBranchTip(ctx, directory, "main"); err != nil || tip != first {
		t.Fatalf("default branch changed: %s %v", tip, err)
	}
}
