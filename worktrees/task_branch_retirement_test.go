package worktrees

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestDeleteTaskRemoteBranchRecovery(t *testing.T) {
	approved := strings.Repeat("a", 40)
	advanced := strings.Repeat("b", 40)
	pushFailed := errors.New("push failed")
	tests := []struct {
		name, branch, initialTip, nextTip string
		pushErr, wantErr                  error
		wantError                         string
		wantPush                          bool
	}{
		{name: "approved tip", branch: "amux/task", initialTip: approved, wantPush: true},
		{name: "already deleted", branch: "amux/task"},
		{name: "default branch", branch: "main", wantError: "default branch cannot be retired"},
		{name: "moved before push", branch: "amux/task", initialTip: advanced, wantErr: ErrTaskBranchMoved},
		{name: "deleted during push", branch: "amux/task", initialTip: approved, pushErr: pushFailed, wantPush: true},
		{name: "moved during push", branch: "amux/task", initialTip: approved, nextTip: advanced, pushErr: pushFailed, wantPush: true, wantErr: ErrTaskBranchMoved},
		{name: "failed push with unchanged tip", branch: "amux/task", initialTip: approved, nextTip: approved, pushErr: pushFailed, wantPush: true, wantErr: pushFailed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			checkout := New(t.TempDir())
			ref := "refs/heads/" + tt.branch
			tracking := "refs/remotes/origin/" + tt.branch
			tip, pushed := tt.initialTip, false
			checkout.observeGit = func(_ context.Context, directory string, args ...string) (string, error) {
				if directory != checkout.directory {
					t.Fatalf("Git ran in %q, want %q", directory, checkout.directory)
				}
				switch strings.Join(args, " ") {
				case "check-ref-format " + ref:
					return "", nil
				case "ls-remote --symref origin HEAD":
					return "ref: refs/heads/main\tHEAD\n" + approved + "\tHEAD\n", nil
				case "ls-remote --refs origin " + ref:
					if tip == "" {
						return "", nil
					}
					return tip + "\t" + ref + "\n", nil
				case "fetch --no-tags origin +" + ref + ":" + tracking:
					return "", nil
				case "rev-parse --verify " + tracking:
					return tip, nil
				case "push --force-with-lease=" + ref + ":" + approved + " -- origin :" + ref:
					pushed, tip = true, tt.nextTip
					return "", tt.pushErr
				default:
					t.Fatalf("unexpected Git command: %q", args)
					return "", nil
				}
			}
			err := checkout.DeleteTaskRemoteBranch(t.Context(), tt.branch, approved)
			if tt.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantError) {
					t.Errorf("DeleteTaskRemoteBranch error\n Recv: %v\n Want: error containing %q", err, tt.wantError)
				}
			} else if !errors.Is(err, tt.wantErr) {
				t.Errorf("DeleteTaskRemoteBranch error\n Recv: %v\n Want: %v", err, tt.wantErr)
			}
			if pushed != tt.wantPush {
				t.Errorf("delete pushed\n Recv: %t\n Want: %t", pushed, tt.wantPush)
			}
		})
	}
}

func TestDeleteTaskRemoteBranchChecksExactTipAndDefault(t *testing.T) {
	requireGitIntegration(t)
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
