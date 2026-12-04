package worktrees

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	projectid "github.com/nitecon/amux/identity/project"
)

func TestReadWorktreeStatus(t *testing.T) {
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
	fixtureGit(t, dir, "init", "--quiet")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := New(dir).ReadWorktreeStatus(ctx); err == nil {
		t.Fatal("cancelled status read succeeded")
	}
}

func TestReadWorktreeStatusForUnbornCheckout(t *testing.T) {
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
