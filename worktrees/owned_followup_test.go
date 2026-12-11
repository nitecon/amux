package worktrees

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestOwnedFollowUpPreservesWorkAndRequiresPublishedHead(t *testing.T) {
	ctx := t.Context()
	origin, directory := t.TempDir(), t.TempDir()
	fixtureGit(t, origin, "init", "--bare", "--initial-branch=main")
	fixtureGit(t, directory, "init", "--initial-branch=main")
	fixtureGit(t, directory, "remote", "add", "origin", origin)
	if err := os.WriteFile(filepath.Join(directory, "tracked"), []byte("base\n"), 0600); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, directory, "add", "tracked")
	fixtureGit(t, directory, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "-m", "base")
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
	head, err := gitValue(ctx, path, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(path, "tracked"), []byte("staged\n"), 0600); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, path, "add", "tracked")
	if err = os.WriteFile(filepath.Join(path, "tracked"), []byte("unstaged\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(path, "new"), []byte("untracked\n"), 0600); err != nil {
		t.Fatal(err)
	}
	request.Published = true
	request.OwnedFollowUp = true
	check := func() {
		t.Helper()
		working, e := os.ReadFile(filepath.Join(path, "tracked"))
		if e != nil || string(working) != "unstaged\n" {
			t.Fatalf("working bytes %q %v", working, e)
		}
		untracked, e := os.ReadFile(filepath.Join(path, "new"))
		if e != nil || string(untracked) != "untracked\n" {
			t.Fatalf("untracked bytes %q %v", untracked, e)
		}
		staged, e := gitValue(ctx, path, "show", ":tracked")
		if e != nil || staged != "staged" {
			t.Fatalf("index %q %v", staged, e)
		}
		current, e := gitValue(ctx, path, "rev-parse", "HEAD")
		if e != nil || current != head {
			t.Fatalf("head %s %v", current, e)
		}
	}
	lease, err = New(directory).EnsureTaskCheckout(ctx, request)
	if err != nil {
		t.Fatalf("owned follow-up: %v", err)
	}
	if other, e := New(path).LockCheckout(); e == nil {
		other.Close()
		t.Fatal("lease not retained")
	}
	lease.Close()
	check()
	ordinary := request
	ordinary.OwnedFollowUp = false
	if _, err = New(directory).EnsureTaskCheckout(ctx, ordinary); err == nil || !strings.Contains(err.Error(), "pending changes") {
		t.Fatalf("new assignment accepted dirty work: %v", err)
	}
	handoff := request
	handoff.HandoffID = uuid.NewString()
	if _, err = New(directory).EnsureTaskCheckout(ctx, handoff); err == nil || !strings.Contains(err.Error(), "pending changes") {
		t.Fatalf("pending handoff accepted dirty work: %v", err)
	}
	mergeHead, err := gitValue(ctx, path, "rev-parse", "--path-format=absolute", "--git-path", "MERGE_HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(mergeHead, []byte(head+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = New(directory).EnsureTaskCheckout(ctx, request); err == nil || !strings.Contains(err.Error(), "unfinished Git operation") {
		t.Fatalf("unfinished merge accepted: %v", err)
	}
	if err = os.Remove(mergeHead); err != nil {
		t.Fatal(err)
	}
	// Create unresolved index entries without relying on a MERGE_HEAD marker.
	index := exec.CommandContext(ctx, "git", "update-index", "--index-info")
	index.Dir = path
	object, err := gitValue(ctx, path, "hash-object", "-w", "tracked")
	if err != nil {
		t.Fatal(err)
	}
	index.Stdin = strings.NewReader("0 " + strings.Repeat("0", len(object)) + "\ttracked\n100644 " + object + " 1\ttracked\n")
	if out, e := index.CombinedOutput(); e != nil {
		t.Fatalf("set unmerged index: %s %v", out, e)
	}
	if _, err = New(directory).EnsureTaskCheckout(ctx, request); err == nil || !strings.Contains(err.Error(), "unresolved") {
		t.Fatalf("unmerged index accepted: %v", err)
	}
	if err = os.WriteFile(filepath.Join(path, "tracked"), []byte("staged\n"), 0600); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, path, "add", "tracked")
	if err = os.WriteFile(filepath.Join(path, "tracked"), []byte("unstaged\n"), 0600); err != nil {
		t.Fatal(err)
	}
	// A published branch that only moved ahead starts the session on the
	// untouched dirty checkout, so the agent can reconcile it.
	peer := t.TempDir()
	fixtureGit(t, peer, "clone", origin, ".")
	fixtureGit(t, peer, "checkout", request.Branch)
	fixtureGit(t, peer, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-m", "remote advance")
	fixtureGit(t, peer, "push", "origin", request.Branch)
	lease, err = New(directory).EnsureTaskCheckout(ctx, request)
	if err != nil {
		t.Fatalf("dirty checkout behind its published branch was stranded: %v", err)
	}
	lease.Close()
	check()
	// A checkout that only moved ahead of its published branch starts too.
	// Windows runners default to core.autocrlf=true, which would rewrite the
	// restored files; the fixture must hand back the exact pending bytes.
	fixtureGit(t, path, "-c", "core.autocrlf=false", "stash", "push", "--include-untracked")
	fixtureGit(t, path, "merge", "--ff-only", "origin/"+request.Branch)
	fixtureGit(t, path, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-m", "local advance")
	fixtureGit(t, path, "-c", "core.autocrlf=false", "stash", "pop", "--index")
	if head, err = gitValue(ctx, path, "rev-parse", "HEAD"); err != nil {
		t.Fatal(err)
	}
	lease, err = New(directory).EnsureTaskCheckout(ctx, request)
	if err != nil {
		t.Fatalf("dirty checkout ahead of its published branch was stranded: %v", err)
	}
	lease.Close()
	check()
	// Divergent history with pending work is still refused.
	fixtureGit(t, peer, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-m", "second remote advance")
	fixtureGit(t, peer, "push", "origin", request.Branch)
	if _, err = New(directory).EnsureTaskCheckout(ctx, request); err == nil || !strings.Contains(err.Error(), "pending changes") {
		t.Fatalf("dirty divergent checkout accepted: %v", err)
	}
	working, err := os.ReadFile(filepath.Join(path, "tracked"))
	if err != nil || string(working) != "unstaged\n" {
		t.Fatalf("divergence check modified work: %q %v", working, err)
	}
}
