package worktrees

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// resumeFixture publishes a task branch, then advances origin/main from a peer
// clone so the base no longer matches the task branch.
type resumeFixture struct {
	origin, directory, path, peer string
	request                       TaskCheckoutRequest
	published                     string
}

func newResumeFixture(t *testing.T) *resumeFixture {
	t.Helper()
	ctx := t.Context()
	f := &resumeFixture{origin: t.TempDir(), directory: t.TempDir(), peer: t.TempDir()}
	fixtureGit(t, f.origin, "init", "--bare", "--initial-branch=main")
	fixtureGit(t, f.directory, "init", "--initial-branch=main")
	fixtureGit(t, f.directory, "remote", "add", "origin", f.origin)
	setFixtureIdentity(t, f.directory)
	if err := os.WriteFile(filepath.Join(f.directory, "tracked"), []byte("base\n"), 0600); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, f.directory, "add", "tracked")
	f.commit(t, f.directory, "base")
	fixtureGit(t, f.directory, "push", "origin", "main")
	var err error
	f.path, err = TaskWorktreePath(t.TempDir(), "demo", uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	f.request = TaskCheckoutRequest{Path: f.path, Branch: "amux/" + filepath.Base(f.path), BaseBranch: "main"}
	lease, err := New(f.directory).EnsureTaskCheckout(ctx, f.request)
	if err != nil {
		t.Fatal(err)
	}
	lease.Close()
	f.request.Published = true
	if f.published, err = gitValue(ctx, f.path, "rev-parse", "HEAD"); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, f.peer, "clone", f.origin, ".")
	setFixtureIdentity(t, f.peer)
	if err := os.WriteFile(filepath.Join(f.peer, "tracked"), []byte("main advanced\n"), 0600); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, f.peer, "add", "tracked")
	f.commit(t, f.peer, "advance main")
	fixtureGit(t, f.peer, "push", "origin", "main")
	if err := os.WriteFile(filepath.Join(f.path, "tracked"), []byte("task work\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.path, "new"), []byte("untracked\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return f
}

// setFixtureIdentity configures the repository (and its linked worktrees) so
// commits, merges and rebases never depend on the host's Git configuration.
func setFixtureIdentity(t *testing.T, directory string) {
	t.Helper()
	fixtureGit(t, directory, "config", "user.name", "Fixture")
	fixtureGit(t, directory, "config", "user.email", "fixture@example.test")
}

func (f *resumeFixture) commit(t *testing.T, directory, message string) {
	t.Helper()
	fixtureGit(t, directory, "commit", "--allow-empty", "-m", message)
}

// expectConflict requires a Git command to stop on a content conflict, so a
// setup failure is never mistaken for the intended conflicted state.
func expectConflict(t *testing.T, path string, args ...string) {
	t.Helper()
	command := exec.CommandContext(t.Context(), "git", args...)
	command.Dir = path
	output, err := command.CombinedOutput()
	if err == nil || !strings.Contains(string(output), "CONFLICT") {
		t.Fatalf("fixture git %s did not stop on a conflict: %v\n%s", args, err, output)
	}
}

// resume starts the checkout twice, as a restart after an answered question
// would, and checks that neither attempt moved HEAD or touched the work.
func (f *resumeFixture) resume(t *testing.T, request TaskCheckoutRequest, tracked string) {
	t.Helper()
	ctx := t.Context()
	head, err := gitValue(ctx, f.path, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	for attempt := range 2 {
		lease, err := New(f.directory).EnsureTaskCheckout(ctx, request)
		if err != nil {
			t.Fatalf("attempt %d: %v", attempt, err)
		}
		if other, err := New(f.path).LockCheckout(); err == nil {
			other.Close()
			t.Fatal("resumed checkout did not retain its lease")
		}
		lease.Close()
		if current, err := gitValue(ctx, f.path, "rev-parse", "HEAD"); err != nil || current != head {
			t.Fatalf("resume moved HEAD from %s to %s: %v", head, current, err)
		}
		if body, err := os.ReadFile(filepath.Join(f.path, "tracked")); err != nil || string(body) != tracked {
			t.Fatalf("tracked work changed: %q %v", body, err)
		}
		if body, err := os.ReadFile(filepath.Join(f.path, "new")); err != nil || string(body) != "untracked\n" {
			t.Fatalf("untracked work changed: %q %v", body, err)
		}
	}
}

func TestDirtyTaskCheckoutResumesAfterBaseAdvances(t *testing.T) {
	for _, exact := range []bool{false, true} {
		name := "task"
		if exact {
			name = "review with exact base"
		}
		t.Run(name, func(t *testing.T) {
			f := newResumeFixture(t)
			request := f.request
			request.ExactBase = exact
			f.resume(t, request, "task work\n")
		})
	}
}

func TestDirtyTaskCheckoutResumesForHandoff(t *testing.T) {
	f := newResumeFixture(t)
	request := f.request
	request.HandoffID = uuid.NewString()
	request.HandoffCommit = f.published
	f.resume(t, request, "task work\n")
	// The handoff was applied, so the agent publishing later commits does
	// not trip the receipt's commit fence on the next restart.
	fixtureGit(t, f.path, "add", "tracked", "new")
	f.commit(t, f.path, "task work")
	fixtureGit(t, f.path, "push", "origin", f.request.Branch)
	lease, err := New(f.directory).EnsureTaskCheckout(t.Context(), request)
	if err != nil {
		t.Fatalf("restart after applied handoff: %v", err)
	}
	lease.Close()
}

func TestTaskCheckoutResumesInProgressMerge(t *testing.T) {
	f := newResumeFixture(t)
	ctx := t.Context()
	fixtureGit(t, f.path, "add", "tracked")
	f.commit(t, f.path, "task work")
	fixtureGit(t, f.path, "fetch", "origin")
	// The merge conflicts on tracked; Git exits non-zero and leaves MERGE_HEAD.
	expectConflict(t, f.path, "-c", "merge.autostash=false", "merge", "--no-ff", "--no-commit", "origin/main")
	unmerged, err := gitValue(ctx, f.path, "ls-files", "--unmerged")
	if err != nil || unmerged == "" {
		t.Fatalf("fixture has no conflict: %q %v", unmerged, err)
	}
	conflicted, err := os.ReadFile(filepath.Join(f.path, "tracked"))
	if err != nil {
		t.Fatal(err)
	}
	f.resume(t, f.request, string(conflicted))
	if operation, err := unfinishedGitOperation(ctx, f.path); err != nil || !operation {
		t.Fatalf("merge state was not preserved: %v %v", operation, err)
	}
}

func TestTaskCheckoutResumesWhenHeadAndPublishedBranchDiffer(t *testing.T) {
	t.Run("published branch ahead of dirty worktree", func(t *testing.T) {
		f := newResumeFixture(t)
		fixtureGit(t, f.peer, "push", "origin", "main:"+f.request.Branch)
		f.resume(t, f.request, "task work\n")
	})
	t.Run("worktree moved to newer main with pending work", func(t *testing.T) {
		f := newResumeFixture(t)
		fixtureGit(t, f.path, "add", "tracked")
		f.commit(t, f.path, "local work")
		fixtureGit(t, f.path, "fetch", "origin")
		if _, err := gitValue(t.Context(), f.path, "merge", "-X", "ours", "origin/main"); err != nil {
			t.Fatal(err)
		}
		f.resume(t, f.request, "task work\n")
	})
	t.Run("clean worktree with unpublished commits", func(t *testing.T) {
		f := newResumeFixture(t)
		fixtureGit(t, f.path, "add", "tracked", "new")
		f.commit(t, f.path, "local work")
		f.resume(t, f.request, "task work\n")
	})
}

func TestNewTaskCheckoutRequiresCleanState(t *testing.T) {
	f := newResumeFixture(t)
	unpublished := f.request
	unpublished.Published = false
	if _, err := New(f.directory).EnsureTaskCheckout(t.Context(), unpublished); err == nil || !strings.Contains(err.Error(), "pending changes") {
		t.Fatalf("unpublished checkout accepted pending work: %v", err)
	}
	if body, err := os.ReadFile(filepath.Join(f.path, "tracked")); err != nil || string(body) != "task work\n" {
		t.Fatalf("refused checkout changed work: %q %v", body, err)
	}
}

func TestTaskCheckoutResumesInProgressRebase(t *testing.T) {
	f := newResumeFixture(t)
	ctx := t.Context()
	fixtureGit(t, f.path, "add", "tracked")
	f.commit(t, f.path, "task work")
	fixtureGit(t, f.path, "fetch", "origin")
	// The rebase stops on the conflict with HEAD detached.
	expectConflict(t, f.path, "-c", "rebase.autostash=false", "rebase", "origin/main")
	if _, err := gitValue(ctx, f.path, "symbolic-ref", "HEAD"); err == nil {
		t.Fatal("fixture rebase did not detach HEAD")
	}
	conflicted, err := os.ReadFile(filepath.Join(f.path, "tracked"))
	if err != nil {
		t.Fatal(err)
	}
	f.resume(t, f.request, string(conflicted))
	if branch, err := rebasingBranch(ctx, f.path); err != nil || branch != f.request.Branch {
		t.Fatalf("rebasing branch %q %v", branch, err)
	}
}

func TestResumeInPlaceRestoresMissingPublishedBranch(t *testing.T) {
	for _, unpublished := range []bool{false, true} {
		name := "dirty"
		if unpublished {
			name = "unpublished commits"
		}
		t.Run(name, func(t *testing.T) {
			f := newResumeFixture(t)
			if unpublished {
				fixtureGit(t, f.path, "add", "tracked")
				f.commit(t, f.path, "local work")
			}
			fixtureGit(t, f.origin, "update-ref", "-d", "refs/heads/"+f.request.Branch)
			request := f.request
			request.RecoveryBranch, request.RecoveryCommit = "main", f.published
			tracked := "task work\n"
			f.resume(t, request, tracked)
			tip, err := remoteBranchTip(t.Context(), f.directory, f.request.Branch)
			if err != nil || tip != f.published {
				t.Fatalf("published branch not restored to %s: %q %v", f.published, tip, err)
			}
		})
	}
}
