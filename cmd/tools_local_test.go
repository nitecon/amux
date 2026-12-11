package main

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestToolsLocalAmbiguityCandidatesCanBeReused(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	for _, name := range []string{"a.go", "b.go"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("package local\nfunc Area() {}\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, command := range [][]string{{"refs"}, {"knowledge", "get"}} {
		args := append([]string{"tools", "--directory", root}, command...)
		_, _, err := runTextCommand(t, append(args, "Area"), "")
		if err == nil {
			t.Fatalf("%v accepted ambiguous name", command)
		}
		var stderr bytes.Buffer
		reportCommandError(&stderr, err)
		_, candidates, found := strings.Cut(strings.TrimSpace(stderr.String()), "candidates: ")
		if !found {
			t.Fatalf("missing candidates: %s", stderr.String())
		}
		for _, candidate := range strings.Split(candidates, ", ") {
			uri, _, _ := strings.Cut(candidate, " (")
			for _, lookup := range [][]string{{"refs"}, {"knowledge", "get"}} {
				lookupArgs := append([]string{"tools", "--directory", root}, lookup...)
				if _, _, err := runTextCommand(t, append(lookupArgs, uri), ""); err != nil {
					t.Fatalf("%v with copied URI %q: %v", lookup, uri, err)
				}
			}
		}
	}
}

func TestToolsLocalCLIWithoutGatewayOrHelpers(t *testing.T) {
	home, root, helpers := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_BUNDLED_DIR", helpers)
	marker := filepath.Join(t.TempDir(), "helper-ran")
	t.Setenv("AMUX_LOCAL_HELPER_MARKER", marker)
	if runtime.GOOS != "windows" {
		if err := os.WriteFile(filepath.Join(helpers, "agent-tools"), []byte("#!/bin/sh\nprintf ran > \"$AMUX_LOCAL_HELPER_MARKER\"\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	toolsMigrationGit(t, root, "init", "-q")
	toolsMigrationGit(t, root, "config", "user.name", "Fixture")
	toolsMigrationGit(t, root, "config", "user.email", "fixture@example.invalid")
	toolsMigrationGit(t, root, "remote", "add", "origin", "https://github.com/example/demo")
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package demo\nfunc Foo() { Bar() }\nfunc Bar() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	toolsMigrationGit(t, root, "add", "main.go")
	toolsMigrationGit(t, root, "commit", "-qm", "fixture")
	other := filepath.Join(t.TempDir(), "other")
	toolsMigrationGit(t, root, "worktree", "add", "-q", "-b", "other", other)
	for _, tc := range []struct{ dir, title string }{{root, "Primary Guide"}, {other, "Other Guide"}} {
		dir := filepath.Join(tc.dir, ".agents/knowledge")
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "guide.md"), []byte("---\ntype: Guide\ntitle: "+tc.title+"\n---\n# "+tc.title+"\n\n## Steps\nlocal needle\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(other, "main.go"), []byte("package demo\nfunc OtherOnly() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(dir string, args ...string) (string, error) {
		t.Helper()
		out, _, err := runTextCommand(t, append([]string{"tools", "--directory", dir}, args...), "")
		return out, err
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"index"}, "local checkout"},
		{[]string{"search", "Foo"}, "Foo"},
		{[]string{"search", "--type", "file", "main"}, "main.go"},
		{[]string{"search", "--type", "knowledge", "needle"}, "guide.md"},
		{[]string{"search", "--type", "all", "Foo"}, "Foo"},
		{[]string{"symbol", "Foo"}, "func Foo"},
		{[]string{"graph", "symbol://github.com/example/demo/main.go#Foo:fn"}, "calls"},
		{[]string{"refs", "symbol://github.com/example/demo/main.go#Foo:fn"}, "calls"},
		{[]string{"imports", "symbol://github.com/example/demo/main.go#Foo:fn"}, "No matching"},
		{[]string{"impls", "symbol://github.com/example/demo/main.go#Foo:fn"}, "No inheritance"},
		{[]string{"knowledge", "get", "Primary Guide"}, "Primary Guide"},
		{[]string{"knowledge", "graph", "Primary Guide"}, "No matching"},
		{[]string{"read", "Primary Guide"}, "local needle"},
		{[]string{"doc", "outline", "Primary Guide"}, "Steps"},
		{[]string{"doc", "section", "Primary Guide", "Steps"}, "local needle"},
	} {
		out, err := run(root, tc.args...)
		if err != nil || !strings.Contains(out, tc.want) {
			t.Fatalf("%v=%q err=%v want=%q", tc.args, out, err, tc.want)
		}
	}
	out, err := run(other, "search", "OtherOnly")
	if err != nil || !strings.Contains(out, "OtherOnly") {
		t.Fatalf("other=%q %v", out, err)
	}
	out, err = run(other, "knowledge", "get", "Primary Guide")
	if err == nil {
		t.Fatalf("foreign guide leaked=%q", out)
	}
	if err := os.WriteFile(filepath.Join(root, "Primary Guide"), []byte("physical priority\n"), 0600); err != nil {
		t.Fatal(err)
	}
	out, err = run(root, "read", "Primary Guide")
	if err != nil || out != "physical priority\n" {
		t.Fatalf("physical=%q %v", out, err)
	}
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package demo\nfunc Changed() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	out, err = run(root, "search", "Changed")
	if err != nil || !strings.Contains(out, "Changed") {
		t.Fatalf("edited=%q %v", out, err)
	}
	out, err = run(other, "search", "Changed")
	if err != nil || strings.Contains(out, "Changed") {
		t.Fatalf("foreign edit=%q %v", out, err)
	}
	for _, args := range [][]string{{"search", "--project=", "Changed"}, {"index", "--project="}, {"symbol", "--project=", "Changed"}, {"read", "--project=", "Primary Guide"}, {"graph", "--project=", "Changed"}, {"knowledge", "--project=", "get", "Primary Guide"}, {"okf", "export", "--project=", "--destination", "invalid"}, {"search", "--project", "bound", "Changed"}} {
		if out, err := run(root, args...); err == nil {
			t.Fatalf("accepted %v=%q", args, out)
		}
	}
	out, err = run(root, "okf", "export", "--destination", "output")
	if err != nil || !strings.Contains(out, "Exported") {
		t.Fatalf("local export=%q %v", out, err)
	}
	if _, err := os.Stat(filepath.Join(root, "output", "code", "main.go.md")); err != nil {
		t.Fatalf("synthesized export: %v", err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("helper executed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".amux")); !os.IsNotExist(err) {
		t.Fatalf("gateway config created: %v", err)
	}
}

func TestToolsLocalCLINoGitOrConfiguration(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_BUNDLED_DIR", t.TempDir())
	if err := os.WriteFile(filepath.Join(root, "plain.go"), []byte("package local\nfunc LocalOnly() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".agents/knowledge"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".agents/knowledge/local.md"), []byte("---\ntype: Guide\ntitle: Local manual\n---\n# Local manual\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args []string
		want string
	}{{[]string{"search", "LocalOnly"}, "LocalOnly"}, {[]string{"knowledge", "get", "Local manual"}, "Local manual"}, {[]string{"read", "Local manual"}, "# Local manual"}} {
		out, _, err := runTextCommand(t, append([]string{"tools", "--directory", root}, tc.args...), "")
		if err != nil || !strings.Contains(out, tc.want) {
			t.Fatalf("%v=%q err=%v", tc.args, out, err)
		}
	}
}
