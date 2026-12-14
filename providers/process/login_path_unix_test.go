//go:build !windows

package process

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestUseLoginShellPathPrependsLoginPath(t *testing.T) {
	shell := filepath.Join(t.TempDir(), "shell")
	// A profile that prints noise before the PATH must not leak into PATH.
	script := "#!/bin/sh\necho 'profile noise'\nPATH=/opt/homebrew/bin:/usr/bin\nexport PATH\nshift\nshift\neval \"$1\"\n"
	if err := os.WriteFile(shell, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TERM", "")
	t.Setenv("SHELL", shell)
	t.Setenv("PATH", "/usr/bin:/bin")

	UseLoginShellPath(context.Background())

	if got, want := os.Getenv("PATH"), "/opt/homebrew/bin:/usr/bin:/bin"; got != want {
		t.Fatalf("PATH = %q, want %q", got, want)
	}
}

func TestUseLoginShellPathSkipsTerminalLaunch(t *testing.T) {
	t.Setenv("TERM", "xterm")
	t.Setenv("SHELL", "/nonexistent")
	t.Setenv("PATH", "/usr/bin")

	UseLoginShellPath(context.Background())

	if got := os.Getenv("PATH"); got != "/usr/bin" {
		t.Fatalf("PATH = %q, want unchanged", got)
	}
}

func TestUseLoginShellPathKeepsPathWhenShellFails(t *testing.T) {
	t.Setenv("TERM", "")
	t.Setenv("SHELL", "/nonexistent")
	t.Setenv("PATH", "/usr/bin")

	UseLoginShellPath(context.Background())

	if got := os.Getenv("PATH"); got != "/usr/bin" {
		t.Fatalf("PATH = %q, want unchanged", got)
	}
}
