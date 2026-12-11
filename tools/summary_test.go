package tools

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestSummaryCurrentCheckout(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "main.go", "package main\n")
	writeFixture(t, root, "README.md", "# project\n")
	writeFixture(t, root, ".hidden", "ignored")
	got, err := Summary(context.Background(), root, ".")
	if err != nil {
		t.Fatal(err)
	}
	want := "Files: 2  Size: 23B\n\nLanguages:\n  .md               1 files  10B\n  .go               1 files  13B\n\nKey files:\n  README.md\n"
	if got != want {
		t.Fatalf("summary=%q\nwant=%q", got, want)
	}
	writeFixture(t, root, "added.txt", "new")
	got, err = Summary(context.Background(), root, ".")
	if err != nil || !strings.Contains(got, "Files: 3  Size: 26B") {
		t.Fatalf("updated summary=%q err=%v", got, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Summary(ctx, root, "."); err != context.Canceled {
		t.Fatalf("canceled summary=%v", err)
	}
	if got, err := Summary(context.Background(), root, "missing"); err != nil || got != "Files: 0  Size: 0B\n\n" {
		t.Fatalf("missing root=%q err=%v", got, err)
	}
	if _, err := Summary(context.Background(), root, "main.go"); err == nil || err.Error() != "Error: path must identify a project resource\n" {
		t.Fatalf("file root error=%v", err)
	}
}

func TestSummaryDoesNotFollowFileSymlinksOutsideCheckout(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	writeFixture(t, root, "inside.go", "123")
	writeFixture(t, outside, "private.txt", "outside")
	if err := os.Symlink(filepath.Join(outside, "private.txt"), filepath.Join(root, "external.txt")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if err := os.Symlink("inside.go", filepath.Join(root, "alias.txt")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	got, err := Summary(context.Background(), root, ".")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "Files: 2  Size: 6B") || strings.Contains(got, "external") {
		t.Fatalf("outside symlink counted or internal alias missing: %q", got)
	}
}

func TestSummaryReferenceParity(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	env := referenceAgentToolsEnv(t)
	version := exec.Command(binary, "--version")
	version.Env = env
	result, err := version.Output()
	if err != nil || strings.TrimSpace(string(result)) != "agent-tools 2.0.0" {
		t.Fatalf("version=%q err=%v", result, err)
	}
	writeFixture(t, root, ".git/info/exclude", "excluded.tmp\n")
	writeFixture(t, root, ".gitignore", "*.log\n")
	writeFixture(t, root, ".ignore", "!/.shown\n")
	writeFixture(t, root, ".shown", "shown")
	writeFixture(t, root, "source/main.go", "package main\n")
	writeFixture(t, root, "source/lib.go", "package lib\n")
	writeFixture(t, root, "source/README.md", "# nested\n")
	writeFixture(t, root, "README.md", "# readme\n")
	writeFixture(t, root, "go.mod", "module example\n")
	writeFixture(t, root, "Makefile", "all:\n")
	writeFixture(t, root, "excluded.tmp", "ignored")
	writeFixture(t, root, "skip.log", "ignored")
	writeFixture(t, root, ".hidden", "ignored")
	command := exec.Command(binary, "summary", ".")
	command.Dir = root
	command.Env = env
	reference, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("reference=%q err=%v", reference, err)
	}
	want := strings.TrimPrefix(string(reference), "No index found. Building...\n")
	got, err := Summary(context.Background(), root, ".")
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("native=%q\nreference=%q", got, want)
	}
}
