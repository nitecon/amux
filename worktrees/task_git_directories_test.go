package worktrees

import (
	"context"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

func gitForTest(t *testing.T, directory string, args ...string) {
	t.Helper()
	if output, err := exec.Command("git", append([]string{"-C", directory}, args...)...).CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, output)
	}
}

func TestTaskGitDirectoriesAndMainCheckoutForManagedWorktreeOnly(t *testing.T) {
	ctx := context.Background()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	main, task := filepath.Join(root, "main"), filepath.Join(root, "task")
	gitForTest(t, root, "init", "-q", "-b", "main", main)
	gitForTest(t, main, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "base")
	gitForTest(t, main, "worktree", "add", "-q", "-b", "task", task)
	if got := New(task).TaskGitDirectories(ctx); got != nil {
		t.Fatalf("unmanaged worktree was granted %q", got)
	}
	if err := markManagedWorktree(ctx, task); err != nil {
		t.Fatal(err)
	}
	want := []string{filepath.Join(main, ".git"), filepath.Join(main, ".git", "worktrees", "task")}
	if got := New(task).TaskGitDirectories(ctx); !slices.Equal(got, want) {
		t.Fatalf("task directories = %q, want %q", got, want)
	}
	if got := New(main).TaskGitDirectories(ctx); got != nil {
		t.Fatalf("main checkout was granted %q", got)
	}
	if got := MainCheckout(ctx, task); got != main {
		t.Fatalf("main checkout of the worktree = %q", got)
	}
	sub := filepath.Join(task, "sub")
	gitForTest(t, root, "init", "-q", sub)
	for _, directory := range []string{main, root, sub} {
		if got := MainCheckout(ctx, directory); got != directory {
			t.Fatalf("MainCheckout(%q) = %q", directory, got)
		}
	}
}
