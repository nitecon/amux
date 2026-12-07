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

func TestToolsLocalIndexAndSearchCLI(t *testing.T) {
	ctx := t.Context()
	home, root := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_LOCAL_INDEX_KEY", "local-cli-key")
	if err := os.WriteFile(filepath.Join(root, "local.go"), []byte("package fixture\nfunc LocalNeedle() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".agents", "knowledge"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".agents", "knowledge", "guide.md"), []byte("---\ntype: Guide\ntitle: Local guide\n---\n# Local guide\nfixture needle\n"), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err = store.InsertProject(ctx, storage.Project{Ident: "local", ChannelName: "local", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	handler, err := gateway.NewHandler(store, "local-cli-key")
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(handler)
	defer host.Close()
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	if err = config.SaveClient(filepath.Join(home, ".amux", "config.yaml"), config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_LOCAL_INDEX_KEY"}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"tools", "--directory", root, "index", "--project", "local"}, "Indexed 1 files"},
		{[]string{"tools", "--directory", root, "search", "--project", "local", "LocalNeedle"}, "LocalNeedle"},
		{[]string{"tools", "--directory", root, "search", "--project", "local", "--kind", "fn", "LocalNeedle"}, "LocalNeedle"},
		{[]string{"tools", "--directory", root, "search", "--project", "local", "--type", "knowledge", "--kind", "Guide", "fixture AND needle"}, "guide.md"},
		{[]string{"tools", "--directory", root, "search", "--project", "local", "--type", "all", "LocalNeedle"}, "symbol"},
		{[]string{"tools", "--directory", root, "find-files", "--extension", "go", "--limit", "1"}, "local.go"},
		{[]string{"tools", "--directory", root, "search", "--project", "local", "--type", "file", "local.go"}, "local.go"},
		{[]string{"tools", "--directory", root, "symbol", "--project", "local", "LocalNeedle"}, "func LocalNeedle()"},
	} {
		out, stderr, err := runTextCommand(t, tc.args, "")
		if err != nil || stderr != "" || !strings.Contains(out, tc.want) {
			t.Fatalf("%v stdout=%q stderr=%q err=%v", tc.args, out, stderr, err)
		}
	}
	out, stderr, err := runTextCommand(t, []string{"tools", "--directory", root, "search", "--project", "local", "--kind", "struct", "LocalNeedle"}, "")
	if err != nil || stderr != "" || out != "" {
		t.Fatalf("wrong kind stdout=%q stderr=%q err=%v", out, stderr, err)
	}
	out, stderr, err = runTextCommand(t, []string{"tools", "--directory", root, "search", "--project", "local", "--type", "knowledge", `"unfinished`}, "")
	if err == nil {
		t.Fatalf("invalid MATCH accepted: stdout=%q stderr=%q", out, stderr)
	}
	out, stderr, err = runTextCommand(t, []string{"tools", "--directory", root, "search", "--project", "local", "--type", "knowledge", "--limit", "0", "needle"}, "")
	if err != nil || stderr != "" || out != "" {
		t.Fatalf("zero knowledge limit stdout=%q stderr=%q err=%v", out, stderr, err)
	}
}
