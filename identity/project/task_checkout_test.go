package project

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestTaskCheckoutPublishesAndRecreatesManagedBranch(t *testing.T) {
	ctx := context.Background()
	origin := t.TempDir()
	git(t, origin, "init", "--bare", "--initial-branch=main")
	directory := t.TempDir()
	git(t, directory, "init", "--initial-branch=main")
	git(t, directory, "remote", "add", "origin", origin)
	git(t, directory, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-m", "base")
	git(t, directory, "push", "origin", "main")
	if branch, err := RemoteDefaultBranch(ctx, directory); err != nil || branch != "main" {
		t.Fatalf("default branch = %q, %v", branch, err)
	}
	path, err := TaskWorktreePath(t.TempDir(), "demo", uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	request := TaskCheckoutRequest{
		Directory: directory, Path: path, Branch: "amux/" + filepath.Base(path), BaseBranch: "main",
	}
	lease, err := EnsureTaskCheckout(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	if !IsManagedWorktree(ctx, path) || IsManagedWorktree(ctx, directory) {
		t.Fatal("managed worktree marker does not identify the task checkout")
	}
	if upstream, err := gitValue(ctx, path, "rev-parse", "--abbrev-ref", "@{upstream}"); err != nil || upstream != "origin/"+request.Branch {
		t.Fatalf("task upstream = %q, %v", upstream, err)
	}
	if locked, err := LockCheckout(path); err == nil {
		_ = locked.Close()
		t.Fatal("a second writer obtained the running checkout")
	}
	if err := lease.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "untracked"), []byte("user work"), 0600); err != nil {
		t.Fatal(err)
	}
	request.Published = true
	if _, err := EnsureTaskCheckout(ctx, request); err == nil || !strings.Contains(err.Error(), "pending changes") {
		t.Fatalf("dirty checkout response = %v", err)
	}
	if err := os.Remove(filepath.Join(path, "untracked")); err != nil {
		t.Fatal(err)
	}
	git(t, directory, "worktree", "remove", path)
	git(t, directory, "branch", "-D", request.Branch)
	lease, err = EnsureTaskCheckout(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	_ = lease.Close()
	git(t, directory, "push", "origin", "--delete", request.Branch)
	if _, err := EnsureTaskCheckout(ctx, request); err == nil || !strings.Contains(err.Error(), "is missing from origin") {
		t.Fatalf("missing published checkout response = %v", err)
	}
}

func TestRepositoryLimitIncludesExternalLFSAndExcludesCheckout(t *testing.T) {
	ctx := context.Background()
	directory := t.TempDir()
	git(t, directory, "init")
	const limit = 1 << 20
	if err := os.WriteFile(filepath.Join(directory, "build-output"), make([]byte, 2*limit), 0600); err != nil {
		t.Fatal(err)
	}
	if above, err := RepositoryExceedsLimit(ctx, directory, limit); err != nil || above {
		t.Fatalf("working checkout affected Git repository measurement: %v, %v", above, err)
	}
	lfs := t.TempDir()
	git(t, directory, "config", "lfs.storage", lfs)
	if err := os.WriteFile(filepath.Join(lfs, "object"), make([]byte, 2*limit), 0600); err != nil {
		t.Fatal(err)
	}
	if above, err := RepositoryExceedsLimit(ctx, directory, limit); err != nil || !above {
		t.Fatalf("external LFS data was not measured: %v, %v", above, err)
	}
}

func TestCheckoutDiscardsUnpublishedManagedWorkOnceAfterForcedHandoff(t *testing.T) {
	ctx := t.Context()
	origin, directory := t.TempDir(), t.TempDir()
	git(t, origin, "init", "--bare", "--initial-branch=main")
	git(t, directory, "init", "--initial-branch=main")
	git(t, directory, "remote", "add", "origin", origin)
	git(t, directory, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-m", "base")
	git(t, directory, "push", "origin", "main")
	path, err := TaskWorktreePath(t.TempDir(), "demo", uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	request := TaskCheckoutRequest{Directory: directory, Path: path, Branch: "amux/" + filepath.Base(path), BaseBranch: "main"}
	lease, err := EnsureTaskCheckout(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	request.Published = true
	request.HandoffID = uuid.NewString()
	request.ForcedHandoff = true
	unpublished := filepath.Join(path, "unpublished")
	if err := os.WriteFile(unpublished, []byte("work from the fenced writer"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureTaskCheckout(ctx, request); err == nil {
		t.Fatal("handoff reached a worktree while its original writer still held the lease")
	}
	lease.Close()
	lease, err = EnsureTaskCheckout(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	lease.Close()
	if _, err := os.Stat(unpublished); !os.IsNotExist(err) {
		t.Fatalf("forced checkout retained unpublished work: %v", err)
	}
	if err := os.WriteFile(unpublished, []byte("work from the successor"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureTaskCheckout(ctx, request); err == nil || !strings.Contains(err.Error(), "pending changes") {
		t.Fatalf("a retry of the same handoff erased successor changes: %v", err)
	}
	content, err := os.ReadFile(unpublished)
	if err != nil || string(content) != "work from the successor" {
		t.Fatalf("successor changes were lost: %q %v", content, err)
	}
}
