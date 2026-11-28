package project

import (
	"errors"
	"testing"
)

func TestDeleteTaskRemoteBranchChecksExactTipAndDefault(t *testing.T) {
	ctx := t.Context()
	origin, directory := t.TempDir(), t.TempDir()
	git(t, origin, "init", "--bare", "--initial-branch=main")
	git(t, directory, "init", "--initial-branch=main")
	git(t, directory, "remote", "add", "origin", origin)
	git(t, directory, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-m", "approved")
	git(t, directory, "push", "origin", "main")
	first, err := gitValue(ctx, directory, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	branch := "amux/task"
	git(t, directory, "checkout", "-b", branch)
	git(t, directory, "push", "origin", branch)
	git(t, directory, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-m", "later")
	git(t, directory, "push", "origin", branch)
	later, err := gitValue(ctx, directory, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if err := DeleteTaskRemoteBranch(ctx, directory, branch, first); !errors.Is(err, ErrTaskBranchMoved) {
		t.Fatalf("moved branch response = %v", err)
	}
	tip, err := remoteBranchTip(ctx, directory, branch)
	if err != nil || tip != later {
		t.Fatalf("moved branch = %s, want %s, error %v", tip, later, err)
	}
	if err := DeleteTaskRemoteBranch(ctx, directory, "main", first); err == nil {
		t.Fatal("refused to preserve default branch")
	}
	for range 2 {
		if err := DeleteTaskRemoteBranch(ctx, directory, branch, later); err != nil {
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
