package main

import (
	"bytes"
	"context"
	"errors"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	"github.com/nitecon/amux/storage"
)

func TestToolsDocumentVirtualAndPhysicalCheckoutSelection(t *testing.T) {
	home, main, task := t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "task")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_BUNDLED_DIR", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "missing"))
	toolsMigrationGit(t, main, "init", "-q")
	toolsMigrationGit(t, main, "config", "user.name", "Fixture")
	toolsMigrationGit(t, main, "config", "user.email", "fixture@example.invalid")
	toolsMigrationGit(t, main, "remote", "add", "origin", "https://github.com/example/virtual")
	if err := os.WriteFile(filepath.Join(main, "initial.txt"), []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	toolsMigrationGit(t, main, "add", "initial.txt")
	toolsMigrationGit(t, main, "commit", "-qm", "fixture")
	toolsMigrationGit(t, main, "worktree", "add", "-qb", "task", task)
	write := func(dir, name, title, body string) {
		t.Helper()
		target := filepath.Join(dir, ".agents", "knowledge")
		if err := os.MkdirAll(target, 0700); err != nil {
			t.Fatal(err)
		}
		text := "---\ntype: Guide\ntitle: " + title + "\n---\n# " + title + "\n\n## Details\n" + body + "\n"
		if err := os.WriteFile(filepath.Join(target, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(main, "main.md", "Primary guide", "primary-only text")
	write(task, "task.md", "Task guide", "task-only text")
	write(main, "duplicate1.md", "Shared title", "one")
	write(main, "duplicate2.md", "Shared title", "two")
	if err := os.WriteFile(filepath.Join(main, "Primary guide"), []byte("# Physical file\nphysical-only text\n"), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(dir string, args ...string) (string, error) {
		t.Helper()
		out, _, err := runTextCommand(t, append([]string{"tools", "--directory", dir}, args...), "")
		return out, err
	}
	// A real path wins even with --project and no gateway configuration.
	for _, args := range [][]string{{"read", "--project", "target", "Primary guide"}, {"doc", "outline", "--project", "target", "Primary guide"}, {"doc", "section", "--project", "target", "Primary guide", "Physical file"}} {
		out, err := run(main, args...)
		if err != nil || !strings.Contains(out, "Physical file") {
			t.Fatalf("physical %v: %q %v", args, out, err)
		}
	}
	if _, err := run(main, "read", "does-not-exist"); err == nil {
		t.Fatal("missing physical file accepted")
	}
	store, err := storage.Open(t.Context(), filepath.Join(t.TempDir(), "gateway.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	remote := "github.com/example/virtual"
	if err = store.InsertProject(t.Context(), storage.Project{Ident: "target", ChannelName: "target", Kind: "repo", CanonicalRemote: &remote}); err != nil {
		t.Fatal(err)
	}
	handler, err := gateway.NewHandler(store, "fixture-key")
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(handler)
	defer host.Close()
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	t.Setenv("AMUX_DOCUMENT_TEST_KEY", "fixture-key")
	if err = config.SaveClient(filepath.Join(home, ".amux/config.yaml"), config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_DOCUMENT_TEST_KEY"}); err != nil {
		t.Fatal(err)
	}
	uri := "okf://github.com/example/virtual/.agents/knowledge/main.md"
	for _, tc := range []struct {
		dir       string
		args      []string
		want, not string
	}{
		{main, []string{"read", "--project", "target", uri}, "primary-only text", "task-only text"},
		{main, []string{"read", "--project", "target", "--lines", "5:6", uri}, "# Primary guide", "task-only text"},
		{main, []string{"doc", "outline", "--project", "target", uri}, "## Details", "task-only text"},
		{main, []string{"doc", "section", "--project", "target", uri, "details"}, "primary-only text", "task-only text"},
		{task, []string{"read", "--project", "target", "Task guide"}, "task-only text", "primary-only text"},
	} {
		out, err := run(tc.dir, tc.args...)
		if err != nil || !strings.Contains(out, tc.want) || strings.Contains(out, tc.not) {
			t.Fatalf("%v: %q %v", tc.args, out, err)
		}
	}
	for _, tc := range []struct {
		dir  string
		args []string
	}{{task, []string{"read", "--project", "target", uri}}, {main, []string{"read", "--project", "target", "Shared title"}}, {main, []string{"doc", "outline", "--project", "target", "Missing resource"}}, {main, []string{"doc", "section", "--project", "target", uri, "Missing section"}}, {main, []string{"read", "--project", "unknown", uri}}} {
		if out, err := run(tc.dir, tc.args...); err == nil {
			t.Fatalf("accepted %v: %q", tc.args, out)
		}
	}
	command := newCommand()
	var output bytes.Buffer
	command.Writer = &output
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err = command.Run(ctx, []string{"amux", "tools", "--directory", main, "read", "--project", "target", uri})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled command: %v", err)
	}
}

func TestToolsDocumentReferenceParity(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	home, root := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "cache"))
	t.Setenv("AGENT_TOOLS_STATE_DIR", filepath.Join(home, "state"))
	t.Setenv("AGENT_TOOLS_NO_UPDATE", "1")
	t.Setenv("AGENT_MEMORY_NO_UPDATE", "1")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, "missing"))
	toolsMigrationGit(t, root, "init", "-q")
	toolsMigrationGit(t, root, "config", "user.name", "Fixture")
	toolsMigrationGit(t, root, "config", "user.email", "fixture@example.invalid")
	toolsMigrationGit(t, root, "remote", "add", "origin", "https://github.com/example/virtual")
	path := filepath.Join(root, ".agents", "knowledge")
	if err = os.MkdirAll(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(path, "guide.md"), []byte("---\ntype: Guide\ntitle: Example guide\n---\n# Example guide\n\n## Details\nBody here.\n"), 0600); err != nil {
		t.Fatal(err)
	}
	toolsMigrationGit(t, root, "add", "-f", ".agents/knowledge/guide.md")
	toolsMigrationGit(t, root, "commit", "-qm", "fixture")
	reference := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(binary, args...)
		cmd.Dir = root
		cmd.Env = os.Environ()
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("reference %v: %s %v", args, out, err)
		}
		return string(out)
	}
	reference("index")
	store, err := storage.Open(t.Context(), filepath.Join(t.TempDir(), "gateway.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	remote := "github.com/example/virtual"
	if err = store.InsertProject(t.Context(), storage.Project{Ident: "target", ChannelName: "target", Kind: "repo", CanonicalRemote: &remote}); err != nil {
		t.Fatal(err)
	}
	handler, err := gateway.NewHandler(store, "fixture-key")
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(handler)
	defer host.Close()
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	t.Setenv("AMUX_DOCUMENT_TEST_KEY", "fixture-key")
	if err = config.SaveClient(filepath.Join(home, ".amux/config.yaml"), config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_DOCUMENT_TEST_KEY"}); err != nil {
		t.Fatal(err)
	}
	uri := "okf://github.com/example/virtual/.agents/knowledge/guide.md"
	for _, tc := range []struct{ ref, args []string }{
		{[]string{"read", uri}, []string{"read", "--project", "target", uri}},
		{[]string{"read", uri, "--lines", "5:7"}, []string{"read", "--project", "target", "--lines", "5:7", uri}},
		{[]string{"doc", "outline", uri}, []string{"doc", "outline", "--project", "target", uri}},
		{[]string{"doc", "section", uri, "Details"}, []string{"doc", "section", "--project", "target", uri, "Details"}},
	} {
		want := reference(tc.ref...)
		out, stderr, err := runTextCommand(t, append([]string{"tools", "--directory", root}, tc.args...), "")
		if err != nil || stderr != "" || out != want {
			t.Fatalf("%v native=%q stderr=%q err=%v reference=%q", tc.args, out, stderr, err, want)
		}
	}
}
