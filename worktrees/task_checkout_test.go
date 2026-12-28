package worktrees

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
)

func TestTaskCheckoutPublishesAndRecreatesManagedBranch(t *testing.T) {
	requireGitIntegration(t)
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
	} else if !errors.Is(err, ErrCheckoutInUse) {
		t.Fatalf("second writer error\n Recv: %v\n Want %v", err, ErrCheckoutInUse)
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
	// A finished task loses its origin branch; reopened work gets it back.
	fixtureGit(t, directory, "worktree", "remove", path)
	fixtureGit(t, directory, "branch", "-D", request.Branch)
	fixtureGit(t, directory, "push", "origin", "--delete", request.Branch)
	lease, err = New(directory).EnsureTaskCheckout(ctx, request)
	if err != nil {
		t.Fatalf("reopened checkout\n Recv: %v\n Want a new worktree", err)
	}
	_ = lease.Close()
	if tip, err := gitValue(ctx, directory, "ls-remote", "--heads", "origin", request.Branch); err != nil || tip == "" {
		t.Fatalf("reopened task branch on origin\n Recv: %q, %v\n Want the branch", tip, err)
	}
}

func TestRepositoryLimitIncludesExternalLFSAndExcludesCheckout(t *testing.T) {
	requireGitIntegration(t)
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
	requireGitIntegration(t)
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
	requireGitIntegration(t)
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
	requireGitIntegration(t)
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
	requireGitIntegration(t)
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
	requireGitIntegration(t)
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

func TestOwnedFollowUpPreservesWorkAndRequiresPublishedHead(t *testing.T) {
	requireGitIntegration(t)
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
	// Remote advancement requires a fast-forward and cannot touch dirty work.
	peer := t.TempDir()
	fixtureGit(t, peer, "clone", origin, ".")
	fixtureGit(t, peer, "checkout", request.Branch)
	fixtureGit(t, peer, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-m", "remote advance")
	fixtureGit(t, peer, "push", "origin", request.Branch)
	if _, err = New(directory).EnsureTaskCheckout(ctx, request); err == nil || !strings.Contains(err.Error(), "pending changes") {
		t.Fatalf("dirty fast-forward accepted: %v", err)
	}
	working, err := os.ReadFile(filepath.Join(path, "tracked"))
	if err != nil || string(working) != "unstaged\n" {
		t.Fatalf("remote advance modified work: %q %v", working, err)
	}
	check()
}

func gitValue(ctx context.Context, directory string, args ...string) (string, error) {
	return New(directory).gitValue(ctx, directory, args...)
}

func markManagedWorktree(ctx context.Context, directory string) error {
	return New(directory).markManagedWorktree(ctx, directory)
}

func remoteBranchTip(ctx context.Context, directory, branch string) (string, error) {
	return New(directory).remoteBranchTip(ctx, directory, branch)
}

func TestRecoverInterruptedTaskCheckout(t *testing.T) {
	base := strings.Repeat("a", 40)
	advanced := strings.Repeat("b", 40)
	tests := []struct {
		name, lock, status, intent, wantError string
		mark, advance                         bool
	}{
		{name: "recover clean"},
		{name: "preserve dirty", status: "?? user-work.txt", wantError: "pending changes"},
		{name: "malformed intent", intent: "{broken", wantError: "invalid checkout creation intent"},
		{name: "foreign lock", lock: "foreign", wantError: "does not own the Git worktree"},
		{name: "missing lock", lock: "remove", wantError: "does not own the Git worktree"},
		{name: "managed and locked, base advanced", mark: true, advance: true},
		{name: "managed and unlocked, base advanced", lock: "remove", mark: true, advance: true},
		{name: "unmarked, base advanced", advance: true, wantError: "does not match the current base"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			directory, err := projectid.CanonicalDirectory(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			parent, err := projectid.CanonicalDirectory(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(parent, "task")
			common := filepath.Join(directory, ".git")
			gitDir := filepath.Join(common, "worktrees", "task")
			if err := os.MkdirAll(gitDir, 0700); err != nil {
				t.Fatal(err)
			}
			gitLock := filepath.Join(gitDir, "locked")
			marker := filepath.Join(gitDir, managedWorktreeMarker)
			userFile := filepath.Join(path, "user-work.txt")
			request := TaskCheckoutRequest{Path: path, Branch: "amux/task", BaseBranch: "main"}
			ref := "refs/heads/" + request.Branch
			mainTip, head := base, ""
			status, published, upstream := "", "", ""
			var lockValue string
			interrupted := errors.New("interrupted after Git created worktree")
			checkout := New(directory)
			checkout.observeGit = func(_ context.Context, runDir string, args ...string) (string, error) {
				switch strings.Join(args, " ") {
				case "check-ref-format " + ref, "check-ref-format refs/heads/main":
					return "", nil
				case "rev-parse --path-format=absolute --git-common-dir":
					return common, nil
				case "rev-parse --absolute-git-dir":
					return gitDir, nil
				case "rev-parse --show-toplevel":
					if runDir != path {
						t.Fatalf("checkout validation ran in %q, want %q", runDir, path)
					}
					return path, nil
				case "symbolic-ref --short HEAD":
					return request.Branch, nil
				case "-c core.fsmonitor=false status --porcelain --untracked-files=all":
					return status, nil
				case "ls-remote --refs origin " + ref:
					return "", nil
				case "ls-remote --refs origin refs/heads/main":
					return mainTip + "\trefs/heads/main", nil
				case "fetch --no-tags origin +refs/heads/main:refs/remotes/origin/main":
					return "", nil
				case "rev-parse --verify refs/remotes/origin/main":
					return mainTip, nil
				case "rev-parse --verify " + ref:
					return "", errors.New("task branch absent")
				case "rev-parse --verify HEAD":
					return head, nil
				case "worktree unlock " + path:
					return "", os.Remove(gitLock)
				case "merge-base --is-ancestor " + base + " " + advanced:
					return "", nil
				case "merge --ff-only " + advanced:
					head = advanced
					return "", nil
				case "push --set-upstream --force-with-lease=" + ref + ": origin " + ref + ":" + ref:
					published = head
					return "", nil
				case "branch --set-upstream-to=origin/" + request.Branch + " " + request.Branch:
					upstream = "origin/" + request.Branch
					return "", nil
				}
				if len(args) == 4 && slices.Equal(args[:3], []string{"rev-parse", "--path-format=absolute", "--git-path"}) {
					return filepath.Join(gitDir, args[3]), nil
				}
				if len(args) == 9 && slices.Equal(args[:3], []string{"worktree", "add", "--lock"}) &&
					strings.HasPrefix(args[3], "--reason=amux:") && slices.Equal(args[4:], []string{"-b", request.Branch, "--", path, base}) && runDir == directory {
					head = base
					lockValue = strings.TrimPrefix(args[3], "--reason=")
					if err := os.Mkdir(path, 0700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(gitLock, []byte(lockValue), 0600); err != nil {
						t.Fatal(err)
					}
					return "", interrupted
				}
				t.Fatalf("unexpected Git command in %q: %q", runDir, args)
				return "", nil
			}
			ctx := t.Context()
			if lease, err := checkout.EnsureTaskCheckout(ctx, request); lease != nil || !errors.Is(err, interrupted) {
				if lease != nil {
					lease.Close()
				}
				t.Fatalf("initial attempt = %v, %v, want no lease and %v", lease, err, interrupted)
			}
			reservation, err := New(path).LockCheckout()
			if err != nil {
				t.Fatalf("interrupted attempt kept its lease: %v", err)
			}
			intent, err := readCheckoutIntent(reservation)
			if err != nil || intent == nil || intent.Head != base || "amux:"+intent.Nonce != lockValue {
				reservation.Close()
				t.Fatalf("interrupted intent = %#v, %v, want base and Git lock nonce", intent, err)
			}
			if tt.intent != "" {
				if err := storage.WriteLockedFile(reservation, []byte(tt.intent)); err != nil {
					reservation.Close()
					t.Fatal(err)
				}
			}
			reservation.Close()
			if tt.lock == "remove" {
				if err := os.Remove(gitLock); err != nil {
					t.Fatal(err)
				}
			} else if tt.lock != "" {
				if err := os.WriteFile(gitLock, []byte(tt.lock), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if tt.mark {
				if err := os.WriteFile(marker, nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if tt.advance {
				mainTip = advanced
			}
			status = tt.status
			if status != "" {
				if err := os.WriteFile(userFile, []byte("user work"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			lease, err := checkout.EnsureTaskCheckout(ctx, request)
			if lease != nil {
				defer lease.Close()
			}
			if tt.wantError != "" {
				if lease != nil || err == nil || !strings.Contains(err.Error(), tt.wantError) || published != "" {
					t.Fatalf("retry = lease %v, error %v, published %q, want rejection containing %q", lease, err, published, tt.wantError)
				}
				if status != "" {
					if data, err := os.ReadFile(userFile); err != nil || string(data) != "user work" {
						t.Errorf("user file = %q, %v, want original content", data, err)
					}
				}
				return
			}
			if err != nil || lease == nil {
				t.Fatalf("retry = %v, %v, want checkout lease", lease, err)
			}
			if intent, err := readCheckoutIntent(lease); err != nil || intent != nil {
				t.Errorf("recovered intent = %#v, %v, want cleared", intent, err)
			}
			if _, err := os.Stat(gitLock); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("recovered worktree lock = %v, want absent", err)
			}
			if !checkout.at(path).IsManagedWorktree(ctx) || published != mainTip || upstream != "origin/"+request.Branch {
				t.Errorf("recovered checkout = published %q, upstream %q, want managed checkout at %q tracking origin/%s", published, upstream, mainTip, request.Branch)
			}
			if other, err := New(path).LockCheckout(); err == nil {
				other.Close()
				t.Error("recovered checkout allowed a second lease")
			}
		})
	}
}

func TestTaskCheckoutRetriesInterruptedGitWorktreeCreation(t *testing.T) {
	requireGitIntegration(t)
	for _, name := range []string{"clean", "user-file", "malformed", "oversized", "wrong-lock", "unlocked-unmarked", "replaced-worktree", "symlink-replacement", "managed-locked", "managed-unlocked", "unmarked-base-advanced"} {
		t.Run(name, func(t *testing.T) {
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
			checkout := New(directory)
			observe := checkout.observeGit
			checkout.observeGit = func(ctx context.Context, directory string, args ...string) (string, error) {
				value, err := observe(ctx, directory, args...)
				if err == nil && len(args) >= 2 && args[0] == "worktree" && args[1] == "add" {
					return value, errors.New("interrupted after Git created worktree")
				}
				return value, err
			}
			lease, err := checkout.EnsureTaskCheckout(ctx, request)
			if lease != nil {
				lease.Close()
			}
			if err == nil || !strings.Contains(err.Error(), "create task worktree") {
				t.Fatalf("expected interrupted worktree creation: %v", err)
			}
			if branch, err := gitValue(ctx, path, "branch", "--show-current"); err != nil || branch != request.Branch {
				t.Fatalf("interrupted Git worktree branch=%q error=%v", branch, err)
			}
			if New(path).IsManagedWorktree(ctx) {
				t.Fatal("interrupted worktree unexpectedly has a managed marker")
			}
			if lease, err := New(path).LockCheckout(); err != nil {
				t.Fatalf("failure did not release lease: %v", err)
			} else {
				lease.Close()
			}

			if name == "user-file" {
				if err := os.WriteFile(filepath.Join(path, "user-work.txt"), []byte("keep user work\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if name == "malformed" || name == "oversized" {
				file, err := New(path).LockCheckout()
				if err != nil {
					t.Fatal(err)
				}
				data := []byte("{broken")
				if name == "oversized" {
					data = make([]byte, maxCheckoutIntentBytes+1)
				}
				if err := storage.WriteLockedFile(file, data); err != nil {
					t.Fatal(err)
				}
				file.Close()
			}
			if name == "symlink-replacement" {
				file, err := New(path).LockCheckout()
				if err != nil {
					t.Fatal(err)
				}
				intent, err := readCheckoutIntent(file)
				file.Close()
				if err != nil || intent == nil {
					t.Fatalf("read creation intent: %v", err)
				}
				moved := path + "-moved"
				fixtureGit(t, directory, "worktree", "unlock", path)
				fixtureGit(t, directory, "worktree", "move", path, moved)
				fixtureGit(t, directory, "worktree", "lock", "--reason=amux:"+intent.Nonce, moved)
				if err := os.Symlink(moved, path); err != nil {
					t.Skipf("creating directory symlink unavailable: %v", err)
				}
			}
			if name == "wrong-lock" || name == "managed-unlocked" || name == "unlocked-unmarked" || name == "replaced-worktree" {
				fixtureGit(t, directory, "worktree", "unlock", path)
				if name == "wrong-lock" {
					fixtureGit(t, directory, "worktree", "lock", "--reason=not-amux-owned", path)
				}
			}
			if name == "replaced-worktree" {
				oldPath := path + "-original"
				fixtureGit(t, directory, "worktree", "move", path, oldPath)
				fixtureGit(t, oldPath, "switch", "-c", "fixture/original")
				fixtureGit(t, directory, "worktree", "add", path, request.Branch)
			}
			if name == "managed-locked" || name == "managed-unlocked" {
				if err := markManagedWorktree(ctx, path); err != nil {
					t.Fatal(err)
				}
			}
			if name == "managed-locked" || name == "managed-unlocked" || name == "unmarked-base-advanced" {
				fixtureGit(t, directory, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-m", "advanced")
				fixtureGit(t, directory, "push", "origin", "main")
			}
			lease, err = New(directory).EnsureTaskCheckout(ctx, request)
			if name == "user-file" || name == "malformed" || name == "oversized" || name == "wrong-lock" || name == "unlocked-unmarked" || name == "replaced-worktree" || name == "symlink-replacement" || name == "unmarked-base-advanced" {
				if lease != nil {
					lease.Close()
					t.Fatal("unsafe interrupted checkout was given to a second writer")
				}
				if err == nil {
					t.Fatal("unsafe interrupted checkout accepted")
				}
				if name == "user-file" {
					if data, readErr := os.ReadFile(filepath.Join(path, "user-work.txt")); readErr != nil || string(data) != "keep user work\n" {
						t.Fatalf("user work changed: %q %v", data, readErr)
					}
				}
				if name == "symlink-replacement" {
					lock, lockErr := gitValue(ctx, path, "rev-parse", "--git-path", "locked")
					data, readErr := os.ReadFile(lock)
					if lockErr != nil || readErr != nil || !strings.HasPrefix(string(data), "amux:") {
						t.Fatalf("moved worktree lock changed: %q %v %v", data, lockErr, readErr)
					}
				}
				if branch, branchErr := gitValue(ctx, path, "branch", "--show-current"); branchErr != nil || branch != request.Branch {
					t.Fatalf("rejected checkout branch=%q error=%v", branch, branchErr)
				}
				if name == "wrong-lock" {
					lock, lockErr := gitValue(ctx, path, "rev-parse", "--git-path", "locked")
					data, readErr := os.ReadFile(lock)
					if lockErr != nil || readErr != nil || strings.TrimSpace(string(data)) != "not-amux-owned" {
						t.Fatalf("foreign lock changed: %q %v %v", data, lockErr, readErr)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("clean interrupted checkout did not recover: %v", err)
			}
			defer lease.Close()
			if !New(path).IsManagedWorktree(ctx) {
				t.Fatal("recovered checkout missing managed marker")
			}
			if data, err := storage.ReadLockedFile(lease, maxCheckoutIntentBytes); err != nil || len(data) != 0 {
				t.Fatalf("recovered checkout intent was not cleared: %q %v", data, err)
			}
			gitLock, err := gitValue(ctx, path, "rev-parse", "--path-format=absolute", "--git-path", "locked")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Lstat(gitLock); !os.IsNotExist(err) {
				t.Fatalf("recovered checkout retained Git creation lock: %v", err)
			}
			if upstream, err := gitValue(ctx, path, "rev-parse", "--abbrev-ref", "@{upstream}"); err != nil || upstream != "origin/"+request.Branch {
				t.Fatalf("recovered upstream=%q error=%v", upstream, err)
			}
			if other, err := New(path).LockCheckout(); err == nil {
				other.Close()
				t.Fatal("recovered checkout allowed a second lease")
			}
		})
	}
}

func TestTaskCheckoutRejectsUnrelatedUnmarkedWorktree(t *testing.T) {
	requireGitIntegration(t)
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
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	branch := "amux/" + filepath.Base(path)
	fixtureGit(t, directory, "worktree", "add", "-b", branch, path, "main")
	lease, err := New(directory).EnsureTaskCheckout(ctx, TaskCheckoutRequest{Path: path, Branch: branch, BaseBranch: "main"})
	if lease != nil {
		lease.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "not this repository's managed worktree") {
		t.Fatalf("unrelated unmarked worktree accepted: %v", err)
	}
	if branchNow, err := gitValue(ctx, path, "branch", "--show-current"); err != nil || branchNow != branch {
		t.Fatalf("unmarked branch changed: %q %v", branchNow, err)
	}
}

func TestTaskCheckoutExistingLocalAncestorFastForwards(t *testing.T) {
	requireGitIntegration(t)
	ctx := t.Context()
	origin, directory := t.TempDir(), t.TempDir()
	fixtureGit(t, origin, "init", "--bare", "--initial-branch=main")
	fixtureGit(t, directory, "init", "--initial-branch=main")
	fixtureGit(t, directory, "remote", "add", "origin", origin)
	fixtureGit(t, directory, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-m", "old")
	path, err := TaskWorktreePath(t.TempDir(), "demo", uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	branch := "amux/" + filepath.Base(path)
	fixtureGit(t, directory, "branch", branch)
	fixtureGit(t, directory, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-m", "new")
	fixtureGit(t, directory, "push", "origin", "main")
	want, err := gitValue(ctx, directory, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	lease, err := New(directory).EnsureTaskCheckout(ctx, TaskCheckoutRequest{Path: path, Branch: branch, BaseBranch: "main"})
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	if head, err := gitValue(ctx, path, "rev-parse", "HEAD"); err != nil || head != want {
		t.Fatalf("checkout HEAD=%q want=%q error=%v", head, want, err)
	}
}

func TestCompletedCommitOnDefaultBranchSatisfiesParentBranchBase(t *testing.T) {
	requireGitIntegration(t)
	tests := []struct {
		name   string
		review bool
	}{
		{name: "review starts at the completed commit", review: true},
		{name: "follow-up starts at the default branch tip"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			origin, directory := t.TempDir(), t.TempDir()
			fixtureGit(t, origin, "init", "--bare", "--initial-branch=main")
			fixtureGit(t, directory, "init", "--initial-branch=main")
			fixtureGit(t, directory, "remote", "add", "origin", origin)
			commit := func(message string) string {
				fixtureGit(t, directory, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-m", message)
				value, err := gitValue(ctx, directory, "rev-parse", "HEAD")
				if err != nil {
					t.Fatal(err)
				}
				return value
			}
			commit("initial")
			fixtureGit(t, directory, "push", "origin", "main", "main:amux/parent")
			completed := commit("completed")
			tip := commit("later")
			fixtureGit(t, directory, "push", "origin", "main")
			path, err := TaskWorktreePath(t.TempDir(), "demo", uuid.NewString())
			if err != nil {
				t.Fatal(err)
			}
			lease, err := New(directory).EnsureTaskCheckout(ctx, TaskCheckoutRequest{
				Path: path, Branch: "amux/" + filepath.Base(path), BaseBranch: "amux/parent",
				BaseCommit: completed, ExactBase: tt.review, DeferPublication: tt.review, BaseFallback: "main",
			})
			if err != nil {
				t.Fatal(err)
			}
			lease.Close()
			want := tip
			if tt.review {
				want = completed
			}
			if got, err := gitValue(ctx, path, "rev-parse", "HEAD"); err != nil || got != want {
				t.Errorf("checkout HEAD\n Recv: %#v\n Want %#v (error=%v)", got, want, err)
			}
		})
	}
}

func TestAdoptTaskCheckoutStartsTheAgentInWhatIsThere(t *testing.T) {
	requireGitIntegration(t)
	tests := []struct {
		name string
		// prepare returns the path the adopted worktree must be at. existing
		// says a worktree is already there.
		existing bool
		saved    bool
		wantFile string
	}{
		{name: "existing worktree with unpublished work is kept as it is", existing: true, wantFile: "draft.txt"},
		{name: "missing worktree continues from the saved task branch", saved: true, wantFile: "saved.txt"},
		{name: "missing worktree without saved work starts at the fallback base"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			origin := t.TempDir()
			fixtureGit(t, origin, "init", "--bare", "--initial-branch=main")
			directory := t.TempDir()
			fixtureGit(t, directory, "init", "--initial-branch=main")
			fixtureGit(t, directory, "config", "user.name", "Fixture")
			fixtureGit(t, directory, "config", "user.email", "fixture@example.test")
			fixtureGit(t, directory, "remote", "add", "origin", origin)
			fixtureGit(t, directory, "commit", "--allow-empty", "-m", "base")
			fixtureGit(t, directory, "push", "origin", "main")
			path, err := TaskWorktreePath(t.TempDir(), "demo", uuid.NewString())
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			request := TaskCheckoutRequest{Path: path, Branch: "amux/" + filepath.Base(path), BaseBranch: "main", BaseFallback: "main"}
			commit := func(directory, file string) {
				if err := os.WriteFile(filepath.Join(directory, file), []byte("work"), 0600); err != nil {
					t.Fatal(err)
				}
				fixtureGit(t, directory, "add", file)
				fixtureGit(t, directory, "commit", "-m", file)
			}
			if tt.existing {
				fixtureGit(t, directory, "worktree", "add", "-b", request.Branch, path, "main")
				commit(path, "draft.txt")
			}
			if tt.saved {
				fixtureGit(t, directory, "checkout", "-b", "elsewhere")
				commit(directory, "saved.txt")
				fixtureGit(t, directory, "push", "origin", "elsewhere:"+request.Branch)
				fixtureGit(t, directory, "checkout", "main")
				fixtureGit(t, directory, "branch", "-D", "elsewhere")
			}
			reason := errors.New("checkout has unpublished or divergent commits")
			lease, err := New(directory).AdoptTaskCheckout(ctx, request, reason)
			if err != nil {
				t.Fatalf("AdoptTaskCheckout\n Recv: %v\n Want a worktree", err)
			}
			defer lease.Close()
			_, statErr := os.Stat(filepath.Join(path, tt.wantFile))
			branch, _ := gitValue(ctx, path, "branch", "--show-current")
			if statErr != nil || branch != request.Branch || !New(path).IsManagedWorktree(ctx) || New(path).CheckoutNote(ctx) != reason.Error() {
				t.Errorf("adopted worktree\n Recv: file error=%v branch=%q managed=%v note=%q\n Want %q on %q, managed, note %q",
					statErr, branch, New(path).IsManagedWorktree(ctx), New(path).CheckoutNote(ctx), tt.wantFile, request.Branch, reason.Error())
			}
		})
	}
}
