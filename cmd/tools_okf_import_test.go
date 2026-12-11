package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	"github.com/nitecon/amux/storage"
)

func TestToolsOKFImportCLIPrivateGateway(t *testing.T) {
	ctx := t.Context()
	home, root, source := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_IMPORT_KEY", "private-key")
	toolsMigrationGit(t, root, "init", "-q")
	toolsMigrationGit(t, root, "config", "user.name", "Fixture")
	toolsMigrationGit(t, root, "config", "user.email", "fixture@example.invalid")
	toolsMigrationGit(t, root, "remote", "add", "origin", "https://github.com/example/demo")
	if err := os.WriteFile(filepath.Join(root, "seed"), []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	toolsMigrationGit(t, root, "add", "seed")
	toolsMigrationGit(t, root, "commit", "-qm", "fixture")
	document := "---\ntype: Guide\ntitle: Imported CLI\nx-exact: 9007199254740993\n---\n# Imported CLI\n"
	if err := os.WriteFile(filepath.Join(source, "guide.md"), []byte(document), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	remote := "github.com/example/demo"
	if err := store.InsertProject(ctx, storage.Project{Ident: "demo", ChannelName: "demo", Kind: "repo", CanonicalRemote: &remote}); err != nil {
		t.Fatal(err)
	}
	handler, err := gateway.NewHandler(store, "private-key")
	if err != nil {
		t.Fatal(err)
	}
	var mutations atomic.Int64
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			mutations.Add(1)
		}
		handler.ServeHTTP(w, r)
	}))
	defer host.Close()
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	if err := config.SaveClient(filepath.Join(home, ".amux/config.yaml"), config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_IMPORT_KEY"}); err != nil {
		t.Fatal(err)
	}
	args := []string{"tools", "--directory", root, "okf", "import", "--project", "demo", source}
	out, stderr, err := runTextCommand(t, args, "")
	if err != nil || stderr != "" || !strings.Contains(out, "okf://github.com/example/demo/.agents/knowledge/guide.md") || mutations.Load() != 0 {
		t.Fatalf("preview=%q stderr=%q err=%v writes=%d", out, stderr, err, mutations.Load())
	}
	if _, err := os.Stat(filepath.Join(root, ".agents")); !os.IsNotExist(err) {
		t.Fatalf("preview created files: %v", err)
	}
	args = append(args, "--apply")
	out, stderr, err = runTextCommand(t, args, "")
	if err != nil || stderr != "" || !strings.Contains(out, "Imported 1 concepts") || mutations.Load() != 0 {
		t.Fatalf("apply=%q stderr=%q err=%v writes=%d", out, stderr, err, mutations.Load())
	}
	data, err := os.ReadFile(filepath.Join(root, ".agents/knowledge/guide.md"))
	if err != nil || string(data) != document {
		t.Fatalf("document=%q err=%v", data, err)
	}
}
