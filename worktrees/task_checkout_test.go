package worktrees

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
	fixtureGit(t, origin, "init", "--bare", "--initial-branch=main")
	directory := t.TempDir()
	fixtureGit(t, directory, "init", "--initial-branch=main")
	fixtureGit(t, directory, "remote", "add", "origin", origin)
	fixtureGit(t, directory, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-m", "base")
	fixtureGit(t, directory, "push", "origin", "main")
	if branch, err := New(directory).RemoteDefaultBranch(ctx); err != nil || branch != "main" {
		t.Fatalf("default branch = %q, %v", branch, err)
	}
	path, err := TaskWorktreePath(t.TempDir(), "demo", uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	request := TaskCheckoutRequest{
		Path: path, Branch: "amux/" + filepath.Base(path), BaseBranch: "main",
	}
	lease, err := New(directory).EnsureTaskCheckout(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	if !New(path).IsManagedWorktree(ctx) || New(directory).IsManagedWorktree(ctx) {
		t.Fatal("managed worktree marker does not identify the task checkout")
	}
	if upstream, err := gitValue(ctx, path, "rev-parse", "--abbrev-ref", "@{upstream}"); err != nil || upstream != "origin/"+request.Branch {
		t.Fatalf("task upstream = %q, %v", upstream, err)
	}
	if locked, err := New(path).LockCheckout(); err == nil {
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
	if _, err := New(directory).EnsureTaskCheckout(ctx, request); err == nil || !strings.Contains(err.Error(), "pending changes") {
		t.Fatalf("dirty checkout response = %v", err)
	}
	if err := os.Remove(filepath.Join(path, "untracked")); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, directory, "worktree", "remove", path)
	fixtureGit(t, directory, "branch", "-D", request.Branch)
	lease, err = New(directory).EnsureTaskCheckout(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	_ = lease.Close()
	fixtureGit(t, directory, "push", "origin", "--delete", request.Branch)
	if _, err := New(directory).EnsureTaskCheckout(ctx, request); err == nil || !strings.Contains(err.Error(), "is missing from origin") {
		t.Fatalf("missing published checkout response = %v", err)
	}
}

func TestRepositoryLimitIncludesExternalLFSAndExcludesCheckout(t *testing.T) {
	ctx := context.Background()
	directory := t.TempDir()
	fixtureGit(t, directory, "init")
	const limit = 1 << 20
	if err := os.WriteFile(filepath.Join(directory, "build-output"), make([]byte, 2*limit), 0600); err != nil {
		t.Fatal(err)
	}
	if above, err := New(directory).RepositoryExceedsLimit(ctx, limit); err != nil || above {
		t.Fatalf("working checkout affected Git repository measurement: %v, %v", above, err)
	}
	lfs := t.TempDir()
	fixtureGit(t, directory, "config", "lfs.storage", lfs)
	if err := os.WriteFile(filepath.Join(lfs, "object"), make([]byte, 2*limit), 0600); err != nil {
		t.Fatal(err)
	}
	if above, err := New(directory).RepositoryExceedsLimit(ctx, limit); err != nil || !above {
		t.Fatalf("external LFS data was not measured: %v, %v", above, err)
	}
}

func TestHandoffPreservesUnpublishedWork(t *testing.T) {
	t.Run("forced receipt has no pinned commit", func(t *testing.T) { testHandoffPreservesUnpublishedWork(t, false) })
	t.Run("voluntary receipt pins the verified commit", func(t *testing.T) { testHandoffPreservesUnpublishedWork(t, true) })
}

func testHandoffPreservesUnpublishedWork(t *testing.T, pinned bool) {
	t.Helper()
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
	request.Published = true
	request.HandoffID = uuid.NewString()
	if pinned {
		request.HandoffCommit, err = gitValue(ctx, path, "rev-parse", "HEAD")
		if err != nil {
			t.Fatal(err)
		}
	}
	tracked, unpublished := filepath.Join(path, "tracked"), filepath.Join(path, "unpublished")
	if err := os.WriteFile(tracked, []byte("staged\n"), 0600); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, path, "add", "tracked")
	if err := os.WriteFile(tracked, []byte("unstaged\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(unpublished, []byte("untracked\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := New(directory).EnsureTaskCheckout(ctx, request); err == nil {
		t.Fatal("handoff reached a worktree while its original writer still held the lease")
	}
	lease.Close()
	for i := 0; i < 2; i++ {
		if _, err := New(directory).EnsureTaskCheckout(ctx, request); err == nil || !strings.Contains(err.Error(), "pending changes") {
			t.Fatalf("dirty handoff attempt %d: %v", i, err)
		}
		if content, err := os.ReadFile(tracked); err != nil || string(content) != "unstaged\n" {
			t.Fatalf("unstaged work lost: %q %v", content, err)
		}
		if content, err := os.ReadFile(unpublished); err != nil || string(content) != "untracked\n" {
			t.Fatalf("untracked work lost: %q %v", content, err)
		}
		if staged, err := gitValue(ctx, path, "show", ":tracked"); err != nil || staged != "staged" {
			t.Fatalf("staged work lost: %q %v", staged, err)
		}
	}
	// Reconcile the fixture's local work explicitly, then show an unpushed
	// commit remains intact and blocks handoff as well.
	fixtureGit(t, path, "add", "tracked", "unpublished")
	fixtureGit(t, path, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "-m", "local work")
	local, err := gitValue(ctx, path, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := New(directory).EnsureTaskCheckout(ctx, request); err == nil || !strings.Contains(err.Error(), "unpublished or divergent commits") {
		t.Fatalf("unpushed commit did not block handoff: %v", err)
	}
	if head, err := gitValue(ctx, path, "rev-parse", "HEAD"); err != nil || head != local {
		t.Fatalf("local commit lost: %s %v", head, err)
	}
	// Publishing is the user's explicit reconciliation. A forced receipt has
	// no commit to pin; a voluntary receipt still fences its verified commit.
	fixtureGit(t, path, "push", "origin", request.Branch)
	if pinned {
		if _, err := New(directory).EnsureTaskCheckout(ctx, request); err == nil || !strings.Contains(err.Error(), "does not match handoff commit") {
			t.Fatalf("stale handoff receipt accepted an advanced branch: %v", err)
		}
		request.HandoffID = uuid.NewString()
		request.HandoffCommit = local // Model a separate receipt for the reconciled branch.
	}
	for i := 0; i < 2; i++ {
		lease, err := New(directory).EnsureTaskCheckout(ctx, request)
		if err != nil {
			t.Fatalf("clean handoff attempt %d: %v", i, err)
		}
		lease.Close()
		if head, err := gitValue(ctx, path, "rev-parse", "HEAD"); err != nil || head != local {
			t.Fatalf("clean handoff changed head: %s %v", head, err)
		}
	}
}

func TestReviewUsesExactCommitOnSurvivingTarget(t *testing.T) {
	ctx := t.Context()
	origin, directory := t.TempDir(), t.TempDir()
	fixtureGit(t, origin, "init", "--bare", "--initial-branch=main")
	fixtureGit(t, directory, "init", "--initial-branch=main")
	fixtureGit(t, directory, "remote", "add", "origin", origin)
	fixtureGit(t, directory, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-m", "submitted")
	submitted, err := gitValue(ctx, directory, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, directory, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-m", "later")
	fixtureGit(t, directory, "push", "origin", "main")
	path, err := TaskWorktreePath(t.TempDir(), "demo", uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	request := TaskCheckoutRequest{
		Path: path, Branch: "amux/" + filepath.Base(path), BaseBranch: "amux/retired",
		BaseCommit: submitted, ExactBase: true, DeferPublication: true, BaseFallback: "main",
	}
	lease, err := New(directory).EnsureTaskCheckout(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	lease.Close()
	if head, err := gitValue(ctx, path, "rev-parse", "HEAD"); err != nil || head != submitted {
		t.Fatalf("review HEAD = %s, want %s, error=%v", head, submitted, err)
	}
	// Publishing the review branch at an already-published commit would only
	// start duplicate CI, so origin gains the branch with its first own commit.
	if remote, err := gitValue(ctx, directory, "ls-remote", "--refs", "origin", "refs/heads/"+request.Branch); err != nil || remote != "" {
		t.Fatalf("review branch was published before it had a commit: %q %v", remote, err)
	}
	if merge, err := gitValue(ctx, path, "config", "branch."+request.Branch+".merge"); err != nil || merge != "refs/heads/"+request.Branch {
		t.Fatalf("review upstream = %q, %v", merge, err)
	}
	resume := request
	resume.Published, resume.RecoveryBranch, resume.RecoveryCommit = true, request.BaseBranch, submitted
	lease, err = New(directory).EnsureTaskCheckout(ctx, resume)
	if err != nil {
		t.Fatalf("resume unpublished review: %v", err)
	}
	lease.Close()
	request.Branch, request.BaseBranch, request.LargeRepository = "main", "main", true
	if lease, err := New(directory).EnsureTaskCheckout(ctx, request); err == nil || !strings.Contains(err.Error(), submitted) {
		if lease != nil {
			lease.Close()
		}
		t.Fatalf("large checkout reviewed an advanced HEAD: %v", err)
	}
}

// An integration evaluation starts at the tip of a base branch origin already
// has, so its branch stays local until work submission pushes a correction.
func TestIntegrationEvaluationStaysLocalAtBaseTip(t *testing.T) {
	ctx := t.Context()
	origin, directory := t.TempDir(), t.TempDir()
	fixtureGit(t, origin, "init", "--bare", "--initial-branch=main")
	fixtureGit(t, directory, "init", "--initial-branch=main")
	fixtureGit(t, directory, "remote", "add", "origin", origin)
	commit := func(message string) string {
		t.Helper()
		fixtureGit(t, directory, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-m", message)
		head, err := gitValue(ctx, directory, "rev-parse", "HEAD")
		if err != nil {
			t.Fatal(err)
		}
		return head
	}
	integrated := commit("integrated")
	started := commit("later")
	fixtureGit(t, directory, "push", "origin", "main")
	path, err := TaskWorktreePath(t.TempDir(), "demo", uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	request := TaskCheckoutRequest{
		Path: path, Branch: "amux/" + filepath.Base(path), BaseBranch: "main",
		BaseCommit: integrated, DeferPublication: true,
	}
	ensure := func(step, want string) {
		t.Helper()
		lease, err := New(directory).EnsureTaskCheckout(ctx, request)
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		lease.Close()
		if head, err := gitValue(ctx, path, "rev-parse", "HEAD"); err != nil || head != want {
			t.Fatalf("%s: HEAD = %s, want %s, error=%v", step, head, want, err)
		}
		if remote, err := gitValue(ctx, directory, "ls-remote", "--refs", "origin", "refs/heads/"+request.Branch); err != nil || remote != "" {
			t.Fatalf("%s: evaluation branch was published without a commit of its own: %q %v", step, remote, err)
		}
	}
	ensure("create", started)
	if merge, err := gitValue(ctx, path, "config", "branch."+request.Branch+".merge"); err != nil || merge != "refs/heads/"+request.Branch {
		t.Fatalf("evaluation upstream = %q, %v", merge, err)
	}
	// Resuming keeps the checkout and its pending edits where it started, even
	// after the base branch moves on.
	request.Published = true
	latest := commit("after the evaluation started")
	fixtureGit(t, directory, "push", "origin", "main")
	draft := filepath.Join(path, "draft")
	if err := os.WriteFile(draft, []byte("correction"), 0600); err != nil {
		t.Fatal(err)
	}
	request.OwnedFollowUp = true
	ensure("resume with pending edits", started)
	if err := os.Remove(draft); err != nil {
		t.Fatal(err)
	}
	request.OwnedFollowUp = false
	ensure("resume", started)
	// A lost worktree is recreated from the base branch.
	fixtureGit(t, directory, "worktree", "remove", "--force", path)
	fixtureGit(t, directory, "branch", "-D", request.Branch)
	ensure("recreate", latest)
	// A commit origin lacks is never discarded or published by the checkout.
	fixtureGit(t, path, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-m", "correction")
	if lease, err := New(directory).EnsureTaskCheckout(ctx, request); err == nil || !strings.Contains(err.Error(), "unpublished or divergent commits") {
		if lease != nil {
			lease.Close()
		}
		t.Fatalf("local evaluation commit response = %v", err)
	}
	// Work submission publishes the correction; later resumes follow that tip.
	fixtureGit(t, path, "push", "origin", request.Branch)
	corrected, err := gitValue(ctx, path, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	lease, err := New(directory).EnsureTaskCheckout(ctx, request)
	if err != nil {
		t.Fatalf("resume published correction: %v", err)
	}
	lease.Close()
	if tip, err := remoteBranchTip(ctx, directory, request.Branch); err != nil || tip != corrected {
		t.Fatalf("published correction = %s, want %s, error=%v", tip, corrected, err)
	}
}

func TestPublishedTaskCheckoutOnlyRecreatesMissingRefWithRemoteEvidence(t *testing.T) {
	ctx := t.Context()
	origin, directory := t.TempDir(), t.TempDir()
	fixtureGit(t, origin, "init", "--bare", "--initial-branch=main")
	fixtureGit(t, directory, "init", "--initial-branch=main")
	fixtureGit(t, directory, "remote", "add", "origin", origin)
	fixtureGit(t, directory, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-m", "base")
	fixtureGit(t, directory, "push", "origin", "main")
	fixtureGit(t, directory, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-m", "submitted")
	submitted, err := gitValue(ctx, directory, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	path, err := TaskWorktreePath(t.TempDir(), "demo", uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	request := TaskCheckoutRequest{
		Path: path, Branch: "amux/" + filepath.Base(path), BaseBranch: "main", Published: true,
		RecoveryBranch: "main", RecoveryCommit: submitted,
	}
	if lease, err := New(directory).EnsureTaskCheckout(ctx, request); err == nil || !strings.Contains(err.Error(), request.Branch) || !strings.Contains(err.Error(), submitted) {
		if lease != nil {
			lease.Close()
		}
		t.Fatalf("local-only commit was accepted as remote evidence: %v", err)
	}
	fixtureGit(t, directory, "push", "origin", "main")
	lease, err := New(directory).EnsureTaskCheckout(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	lease.Close()
	if tip, err := remoteBranchTip(ctx, directory, request.Branch); err != nil || tip != submitted {
		t.Fatalf("recovered tip = %s, want %s, error=%v", tip, submitted, err)
	}
}

func TestMissingWorktreeRetainsPublishedAncestorAndRejectsUnpublishedCommits(t *testing.T) {
	for _, mode := range []string{"published ancestor", "unpublished descendant", "divergent"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			origin, directory := t.TempDir(), t.TempDir()
			fixtureGit(t, origin, "init", "--bare", "--initial-branch=main")
			fixtureGit(t, directory, "init", "--initial-branch=main")
			fixtureGit(t, directory, "remote", "add", "origin", origin)
			fixtureGit(t, directory, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-m", "base")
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
			if err := lease.Close(); err != nil {
				t.Fatal(err)
			}
			fixtureGit(t, directory, "worktree", "remove", path)
			other := filepath.Join(t.TempDir(), "clone")
			fixtureGit(t, filepath.Dir(other), "clone", origin, other)
			fixtureGit(t, other, "checkout", "-b", request.Branch, "--track", "origin/"+request.Branch)
			fixtureGit(t, other, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-m", "published")
			fixtureGit(t, other, "push", "origin", request.Branch)
			published, err := gitValue(ctx, other, "rev-parse", "HEAD")
			if err != nil {
				t.Fatal(err)
			}
			if mode != "published ancestor" {
				if mode == "unpublished descendant" {
					fixtureGit(t, directory, "fetch", "origin", request.Branch)
					fixtureGit(t, directory, "branch", "-f", request.Branch, "FETCH_HEAD")
				}
				localPath := filepath.Join(t.TempDir(), "local")
				fixtureGit(t, directory, "worktree", "add", localPath, request.Branch)
				fixtureGit(t, localPath, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-m", "unpublished")
				fixtureGit(t, directory, "worktree", "remove", localPath)
			}
			before, err := gitValue(ctx, directory, "rev-parse", "refs/heads/"+request.Branch)
			if err != nil {
				t.Fatal(err)
			}
			request.Published = true
			lease, err = New(directory).EnsureTaskCheckout(ctx, request)
			if mode == "published ancestor" {
				if err != nil {
					t.Fatalf("published ancestor rejected: %v", err)
				}
				defer lease.Close()
				head, err := gitValue(ctx, path, "rev-parse", "HEAD")
				if err != nil || head != published {
					t.Fatalf("head=%s published=%s err=%v", head, published, err)
				}
			} else {
				if err == nil {
					lease.Close()
					t.Fatal("accepted unpublished work")
				}
				if !strings.Contains(err.Error(), "has unpublished commits") {
					t.Fatalf("unexpected rejection: %v", err)
				}
				after, readErr := gitValue(ctx, directory, "rev-parse", "refs/heads/"+request.Branch)
				if readErr != nil || after != before {
					t.Fatalf("unpublished branch changed from %s to %s: %v", before, after, readErr)
				}
				if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
					t.Fatalf("unexpected checkout path: %v", statErr)
				}
			}
		})
	}
}
