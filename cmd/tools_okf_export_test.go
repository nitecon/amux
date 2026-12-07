package main

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	"github.com/nitecon/amux/storage"
)

func TestToolsOKFExportCLIPrivateGateway(t *testing.T) {
	ctx := t.Context()
	home, root := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_EXPORT_KEY", "private-key")
	if err := os.WriteFile(filepath.Join(root, "service.go"), []byte("package fixture\nfunc Exported() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.InsertProject(ctx, storage.Project{Ident: "local", ChannelName: "local", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	handler, err := gateway.NewHandler(store, "private-key")
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(handler)
	defer host.Close()
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	if err := config.SaveClient(filepath.Join(home, ".amux/config.yaml"), config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_EXPORT_KEY"}); err != nil {
		t.Fatal(err)
	}
	args := []string{"tools", "--directory", root, "okf", "export", "--project", "local", "--destination", "export", "--with-index"}
	out, stderr, err := runTextCommand(t, args, "")
	if err != nil || stderr != "" || !strings.Contains(out, "Exported 2 concepts") {
		t.Fatalf("out=%q stderr=%q err=%v", out, stderr, err)
	}
	for _, name := range []string{"index.md", "code/service.go.md"} {
		if _, err := os.Stat(filepath.Join(root, "export", filepath.FromSlash(name))); err != nil {
			t.Fatal(err)
		}
	}
}

func TestToolsOKFExportCLIBundleOffline(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if err := os.Mkdir(filepath.Join(root, "bundle"), 0700); err != nil {
		t.Fatal(err)
	}
	doc := "---\ntype: Guide\ntitle: Offline\n---\nbody\n"
	if err := os.WriteFile(filepath.Join(root, "bundle", "guide.md"), []byte(doc), 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{"tools", "--directory", root, "okf", "export", "bundle", "--destination", "out"}
	out, stderr, err := runTextCommand(t, args, "")
	if err != nil || stderr != "" || !strings.Contains(out, "Exported 1 concepts") {
		t.Fatalf("out=%q stderr=%q err=%v", out, stderr, err)
	}
	if _, err := os.Stat(filepath.Join(root, "out", "guide.md")); err != nil {
		t.Fatal(err)
	}
}
