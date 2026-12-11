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

func TestToolsSyncCLIRealGateway(t *testing.T) {
	home, dir := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_SYNC_CLI_KEY", "fixture-key")
	store, err := storage.Open(t.Context(), filepath.Join(t.TempDir(), "gateway.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	handler, err := gateway.NewHandler(store, "fixture-key")
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(handler)
	defer host.Close()
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	path, err := config.DefaultClientPath()
	if err != nil {
		t.Fatal(err)
	}
	if err = config.SaveClient(path, config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_SYNC_CLI_KEY"}); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "agent.md"), []byte("body"), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, error) {
		return runMemoryCLI(t.Context(), append([]string{"tools", "--directory", dir, "sync"}, args...)...)
	}
	if out, err := run("push", "--kind", "agent", "agent.md"); err != nil || !strings.Contains(out, "agent") {
		t.Fatalf("push=%q %v", out, err)
	}
	if out, err := run("list", "--kind", "agent"); err != nil || !strings.Contains(out, `"name":"agent"`) {
		t.Fatalf("list=%q %v", out, err)
	}
	if _, err := run("pull", "--destination", "download", "agent"); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "download", "agent.md")); err != nil || string(data) != "body" {
		t.Fatalf("download=%q %v", data, err)
	}
	if out, err := run("all"); err != nil || !strings.Contains(out, "Sync complete") {
		t.Fatalf("all=%q %v", out, err)
	}
	if _, err := run("delete", "agent"); err != nil {
		t.Fatal(err)
	}
}

func TestToolsSyncAllRelativeDirectoryPullsToSelectedCheckout(t *testing.T) {
	home, parent := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_SYNC_CLI_KEY", "fixture-key")
	t.Chdir(parent)
	if err := os.Mkdir("checkout", 0700); err != nil {
		t.Fatal(err)
	}
	store, err := storage.Open(t.Context(), filepath.Join(t.TempDir(), "gateway.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	handler, err := gateway.NewHandler(store, "fixture-key")
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(handler)
	defer host.Close()
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	path, err := config.DefaultClientPath()
	if err != nil {
		t.Fatal(err)
	}
	if err = config.SaveClient(path, config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_SYNC_CLI_KEY"}); err != nil {
		t.Fatal(err)
	}
	content := "remote only"
	if err = store.UpsertSkill(t.Context(), storage.SkillRecord{Name: "remote", Kind: "command", ZipData: []byte{}, Content: &content, Size: int64(len(content)), Checksum: "fixture"}); err != nil {
		t.Fatal(err)
	}
	out, err := runMemoryCLI(t.Context(), "tools", "--directory", "checkout", "sync", "all")
	if err != nil {
		t.Fatalf("sync=%q %v", out, err)
	}
	data, err := os.ReadFile(filepath.Join(parent, "checkout", "remote.md"))
	if err != nil || string(data) != content {
		t.Fatalf("selected checkout data=%q err=%v", data, err)
	}
	if _, err = os.Stat(filepath.Join(parent, "checkout", "checkout")); !os.IsNotExist(err) {
		t.Fatalf("nested checkout created: %v", err)
	}
}
