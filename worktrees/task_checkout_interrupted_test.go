package worktrees

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/nitecon/amux/storage"
)

// The copied test executable delegates to real Git, then simulates an error
// after Git has successfully created the worktree and branch.
func TestMain(m *testing.M) {
	if os.Getenv("AMUX_CHECKOUT_GIT_WRAPPER") == "1" {
		command := exec.Command(os.Getenv("AMUX_CHECKOUT_REAL_GIT"), os.Args[1:]...)
		command.Stdin, command.Stdout, command.Stderr = os.Stdin, os.Stdout, os.Stderr
		if err := command.Run(); err != nil {
			if exit, ok := err.(*exec.ExitError); ok {
				os.Exit(exit.ExitCode())
			}
			os.Exit(1)
		}
		for i := 1; i+1 < len(os.Args); i++ {
			if os.Args[i] == "worktree" && os.Args[i+1] == "add" {
				os.Exit(73)
			}
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestTaskCheckoutRetriesInterruptedGitWorktreeCreation(t *testing.T) {
	for _, name := range []string{"clean", "user-file", "malformed", "oversized", "wrong-lock", "unlocked-unmarked", "replaced-worktree", "symlink-replacement", "managed-locked", "managed-unlocked", "unmarked-base-advanced"} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			origin, directory := t.TempDir(), t.TempDir()
			fixtureGit(t, origin, "init", "--bare", "--initial-branch=main")
			fixtureGit(t, directory, "init", "--initial-branch=main")
			fixtureGit(t, directory, "remote", "add", "origin", origin)
			fixtureGit(t, directory, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-m", "base")
			fixtureGit(t, directory, "push", "origin", "main")
			realGit, err := exec.LookPath("git")
			if err != nil {
				t.Fatal(err)
			}
			realGit, err = filepath.Abs(realGit)
			if err != nil {
				t.Fatal(err)
			}
			wrapper := t.TempDir()
			binaryName := "git"
			if runtime.GOOS == "windows" {
				binaryName += ".exe"
			}
			executable, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(executable)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(wrapper, binaryName), data, 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("AMUX_CHECKOUT_REAL_GIT", realGit)
			t.Setenv("AMUX_CHECKOUT_GIT_WRAPPER", "1")
			// The copied race-enabled test binary is launched once per Git
			// command. Avoid the race runtime's one-second exit delay in those
			// short-lived fixture children.
			t.Setenv("GORACE", strings.TrimSpace(os.Getenv("GORACE")+" atexit_sleep_ms=0"))
			originalPath := os.Getenv("PATH")
			t.Setenv("PATH", wrapper+string(os.PathListSeparator)+originalPath)
			path, err := TaskWorktreePath(t.TempDir(), "demo", uuid.NewString())
			if err != nil {
				t.Fatal(err)
			}
			request := TaskCheckoutRequest{Path: path, Branch: "amux/" + filepath.Base(path), BaseBranch: "main"}
			lease, err := New(directory).EnsureTaskCheckout(ctx, request)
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
			t.Setenv("AMUX_CHECKOUT_GIT_WRAPPER", "0")
			t.Setenv("PATH", originalPath)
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
