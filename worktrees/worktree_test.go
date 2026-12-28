package worktrees

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	projectid "github.com/nitecon/amux/identity/project"
)

func TestReadWorktreeStatus(t *testing.T) {
	requireGitIntegration(t)
	dir := t.TempDir()
	fixtureGit(t, dir, "init", "--quiet", "-b", "main")
	fixtureGit(t, dir, "config", "user.name", "Fixture")
	fixtureGit(t, dir, "config", "user.email", "fixture@example.test")
	for i := 1; i <= 9; i++ {
		if err := os.WriteFile(filepath.Join(dir, "commit.txt"), []byte(fmt.Sprint(i)), 0600); err != nil {
			t.Fatal(err)
		}
		fixtureGit(t, dir, "add", "commit.txt")
		fixtureGit(t, dir, "commit", "--quiet", "-m", fmt.Sprintf("commit %d", i))
	}
	if err := os.WriteFile(filepath.Join(dir, "untracked.txt"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := New(dir).ReadWorktreeStatus(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.Branch != "main" || got.Changes != "?? untracked.txt" || len(got.Commits) != 8 || !strings.Contains(got.Commits[0], "commit 9") || strings.Contains(strings.Join(got.Commits, "\n"), "commit 1\n") {
		t.Fatalf("status = %+v", got)
	}
}

func TestReadWorktreeStatusHonorsCancellation(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := New(dir).ReadWorktreeStatus(ctx); err == nil {
		t.Fatal("cancelled status read succeeded")
	}
}

func TestReadWorktreeStatusObservations(t *testing.T) {
	gitError := errors.New("git exited with status 128")
	tests := []struct {
		name, log                string
		logErr, headErr, wantErr error
		want                     []string
	}{
		{name: "commits with Windows newlines", log: "a1  newest\r\nb2  oldest\r\n", want: []string{"a1  newest", "b2  oldest"}},
		{name: "unborn checkout", logErr: gitError, headErr: gitError},
		{name: "log fails for an existing commit", logErr: gitError, wantErr: gitError},
		{name: "log deadline", logErr: context.DeadlineExceeded, wantErr: context.DeadlineExceeded},
		{name: "HEAD canceled while checking unborn checkout", logErr: gitError, headErr: context.Canceled, wantErr: context.Canceled},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			w := New(dir)
			w.observeGit = func(_ context.Context, directory string, args ...string) (string, error) {
				if directory != dir {
					t.Fatalf("observeGit directory = %q, want %q", directory, dir)
				}
				switch strings.Join(args, " ") {
				case "branch --show-current":
					return "main\r\n", nil
				case "-c core.fsmonitor=false status --short":
					return "?? untracked.txt\r\n", nil
				case "log -8 --format=%h  %s":
					return tt.log, tt.logErr
				case "rev-parse --verify --quiet HEAD":
					if projectid.IsGitContextError(tt.logErr) {
						t.Fatal("read HEAD after Git context failure")
					}
					return "a1\n", tt.headErr
				default:
					t.Fatalf("unexpected Git command: %q", args)
					return "", nil
				}
			}
			got, err := w.readWorktreeStatus(t.Context(), dir)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("readWorktreeStatus error\n Recv: %v\n Want: %v", err, tt.wantErr)
			}
			if err == nil && (got.Branch != "main" || got.Changes != "?? untracked.txt" || !slices.Equal(got.Commits, tt.want)) {
				t.Errorf("readWorktreeStatus\n Recv: %#v\n Want: branch main, untracked.txt, commits %#v", got, tt.want)
			}
		})
	}
}

func TestReadWorktreeStatusForUnbornCheckout(t *testing.T) {
	requireGitIntegration(t)
	dir := t.TempDir()
	fixtureGit(t, dir, "init", "--quiet", "-b", "initial")
	if err := os.WriteFile(filepath.Join(dir, "untracked.txt"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := New(dir).ReadWorktreeStatus(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.Branch != "initial" || got.Changes != "?? untracked.txt" || len(got.Commits) != 0 {
		t.Fatalf("unborn checkout status = %+v", got)
	}
}

func TestReadWorktreeStatusDisablesConfiguredFSMonitor(t *testing.T) {
	requireGitIntegration(t)
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses a local shell hook")
	}
	dir := t.TempDir()
	fixtureGit(t, dir, "init", "--quiet", "-b", "main")
	marker := filepath.Join(t.TempDir(), "fsmonitor-ran")
	hook := filepath.Join(t.TempDir(), "fsmonitor")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\ntouch \""+marker+"\"\necho token\n"), 0700); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, dir, "config", "core.fsmonitor", hook)
	if _, err := New(dir).ReadWorktreeStatus(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("configured fsmonitor executed during status read: stat err=%v", err)
	}
}

func fixtureGit(t *testing.T, directory string, args ...string) {
	t.Helper()
	if _, err := projectid.ObserveGit(t.Context(), directory, args...); err != nil {
		t.Fatalf("fixture git: %v", err)
	}
}

func requireGitIntegration(t *testing.T) {
	t.Helper()
	if os.Getenv("AMUX_INTEGRATION") != "1" {
		t.Skip("set AMUX_INTEGRATION=1 to exercise real Git")
	}
}
