package main

import (
	"context"
	"database/sql"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/tools"
)

func TestToolsKnowledgeImportedAndAuthoredCLI(t *testing.T) {
	t.Setenv("AMUX_GATEWAY_PROJECT", "")
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	if err := os.MkdirAll(repo, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", filepath.Join(root, "home"))
	t.Setenv("USERPROFILE", filepath.Join(root, "home"))
	t.Setenv("AMUX_BUNDLED_DIR", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(root, "no-git-config"))
	toolsMigrationGit(t, repo, "init", "-q")
	toolsMigrationGit(t, repo, "config", "user.name", "Fixture")
	toolsMigrationGit(t, repo, "config", "user.email", "fixture@example.invalid")
	toolsMigrationGit(t, repo, "remote", "add", "origin", "https://github.com/example/fixture")
	if err := os.MkdirAll(filepath.Join(repo, ".agents/knowledge"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".agents/knowledge/a.md"), []byte("---\ntype: Service\ntitle: Alpha service\n---\n# Alpha service\n[Beta](b.md)\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".agents/knowledge/b.md"), []byte("---\ntype: Service\ntitle: Beta service\n---\n# Beta service\n"), 0600); err != nil {
		t.Fatal(err)
	}
	toolsMigrationGit(t, repo, "add", ".")
	toolsMigrationGit(t, repo, "commit", "-qm", "fixture")
	path := migrationToolsSource(t, filepath.Join(root, "source.sqlite"))
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`UPDATE resources SET external_id='source-id',title='Imported service',kind='Service',origin_id='bundle' WHERE id=1; INSERT INTO edges(id,src_resource_id,dst_ref,relation,confidence,extractor,source_resource_id,source_version_id,content_hash) VALUES(21,1,'https://example.invalid/opaque','cites','extracted','okf/0.2',1,102,'edge-hash')`)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	source, err := tools.ReadKnowledgeSource(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if err = tools.ImportKnowledgeGit(t.Context(), source, tools.KnowledgeGitImport{SourceNamespace: "agent-tools", SourceProject: "source-project", DestinationProject: "target", Checkout: repo, Directory: "knowledge/import"}); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, error) {
		t.Helper()
		out, _, err := runTextCommand(t, append([]string{"tools", "--directory", repo, "knowledge"}, args...), "")
		return out, err
	}
	uri := "okf://source-project/guide"
	out, err := run("--project", "target", "--import-directory", "knowledge/import", "get", uri)
	if err != nil || !strings.Contains(out, "uri: "+uri) || !strings.Contains(out, "current private body") {
		t.Fatalf("import get=%q %v", out, err)
	}
	out, err = run("--import-directory", "knowledge/import", "get", uri)
	if err != nil || !strings.Contains(out, "uri: "+uri) || !strings.Contains(out, "current private body") {
		t.Fatalf("local import get=%q %v", out, err)
	}
	out, err = run("--project", "target", "--import-directory", "knowledge/import", "graph", uri)
	if err != nil || !strings.Contains(out, "cites "+uri+" -> ?https://example.invalid/opaque") {
		t.Fatalf("import graph=%q %v", out, err)
	}
	out, err = run("--project", "target", "--import-directory", "knowledge/import", "graph", "--depth", "0", uri)
	if err != nil || !strings.Contains(out, "No matching relationships") {
		t.Fatalf("zero-depth graph=%q %v", out, err)
	}
	for _, args := range [][]string{{"--project", "wrong", "--import-directory", "knowledge/import", "get", uri}, {"--project", "target", "--import-directory", "knowledge/import", "get", "missing"}, {"--project", "target", "--import-directory", "../escape", "get", uri}, {"--project", "", "--import-directory", "knowledge/import", "get", uri}} {
		if out, err := run(args...); err == nil {
			t.Fatalf("accepted %v: %q", args, out)
		}
	}
	for _, args := range [][]string{{"--project", "target", "--import-directory", "knowledge/import", "graph", "--direction", "bad", uri}, {"--project", "target", "--import-directory", "knowledge/import", "graph", "--depth", "-1", uri}, {"--project", "target", "--import-directory", "knowledge/import", "get"}} {
		if out, err := run(args...); err == nil {
			t.Fatalf("accepted invalid args %v: %q", args, out)
		}
	}
	store, err := storage.Open(t.Context(), filepath.Join(root, "gateway.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	remote := "github.com/example/fixture"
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
	t.Setenv("AMUX_KNOWLEDGE_TEST_KEY", "fixture-key")
	if err = config.SaveClient(filepath.Join(root, "home/.amux/config.yaml"), config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_KNOWLEDGE_TEST_KEY"}); err != nil {
		t.Fatal(err)
	}
	out, err = run("--project", "target", "get", "Alpha service")
	if err != nil || !strings.Contains(out, "uri: okf://") || !strings.Contains(out, "Alpha service") {
		t.Fatalf("authored get=%q %v", out, err)
	}
	out, err = run("--project", "target", "get", uri)
	if err != nil || !strings.Contains(out, "current private body") {
		t.Fatalf("composed imported get=%q %v", out, err)
	}
	out, err = run("--project", "target", "graph", "Alpha service")
	if err != nil || !strings.Contains(out, "links_to") || !strings.Contains(out, "b.md") {
		t.Fatalf("authored graph=%q %v", out, err)
	}
	if out, err = run("--project", "target", "get", "absent resource"); err == nil {
		t.Fatalf("unknown authored resource accepted: %q", out)
	}
	// Without --project the bound worker and the registered checkout reach the
	// same gateway project as the explicit flag.
	// Each gateway read raises the access count, so compare without it.
	card := func(out string) string { return regexp.MustCompile(`accesses: \d+`).ReplaceAllString(out, "") }
	explicit, err := run("--project", "target", "get", "Alpha service")
	if err != nil || !strings.Contains(explicit, "accesses: ") {
		t.Fatalf("explicit get=%q %v", explicit, err)
	}
	t.Setenv("AMUX_GATEWAY_PROJECT", "target")
	if out, err = run("get", "Alpha service"); err != nil || out == explicit || card(out) != card(explicit) {
		t.Fatalf("bound worker get=%q %v", out, err)
	}
	t.Setenv("AMUX_GATEWAY_PROJECT", "unregistered")
	if out, err = run("get", "Alpha service"); err == nil {
		t.Fatalf("bound worker used a local snapshot: %q", out)
	}
	t.Setenv("AMUX_GATEWAY_PROJECT", "")
	if err = config.SaveClient(filepath.Join(root, "home/.amux/config.yaml"), config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_KNOWLEDGE_TEST_KEY", Projects: map[string]string{"target": repo}}); err != nil {
		t.Fatal(err)
	}
	t.Chdir(repo)
	if out, err = run("get", "Alpha service"); err != nil || out == explicit || card(out) != card(explicit) {
		t.Fatalf("registered checkout get=%q %v", out, err)
	}
}
