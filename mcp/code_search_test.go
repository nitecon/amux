package mcp

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	"github.com/nitecon/amux/storage"
)

func TestNativeCodeSearchUsesSelectedWorktreesWithoutHelpers(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git unavailable")
	}
	ctx := t.Context()
	main, task := symbolMCPWorktrees(t)
	if err := os.WriteFile(filepath.Join(main, "main.go"), []byte("package demo\nfunc MainOnly() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(task, "main.go"), []byte("package demo\nfunc TaskOnly() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(task, "task-note.txt"), []byte("task dirty file\n"), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "gateway.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	remote := "github.com/example/demo"
	if err = store.InsertProject(ctx, storage.Project{Ident: "demo", ChannelName: "demo", Kind: "repo", CanonicalRemote: &remote}); err != nil {
		t.Fatal(err)
	}
	handler, err := gateway.NewHandler(store, "code-symbol-test-secret")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	home, bundles := t.TempDir(), t.TempDir()
	if err = config.SaveClient(filepath.Join(home, ".amux", "config.yaml"), config.Client{GatewayEndpoint: server.URL, APIKeyEnv: "AMUX_CODE_SYMBOL_TEST_KEY"}); err != nil {
		t.Fatal(err)
	}
	a, ca := connectCodeSymbolMCP(t, home, bundles, main, true)
	defer a.Close()
	b, cb := connectCodeSymbolMCP(t, home, bundles, task, true)
	defer b.Close()
	list, err := a.ListTools(ca, nil)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, tool := range list.Tools {
		if tool.Name == "code_search" {
			found = true
			if !strings.Contains(tool.Description, "Knowledge and all searches require") {
				t.Fatalf("description=%q", tool.Description)
			}
		}
	}
	if !found {
		t.Fatal("native code_search missing without helper")
	}
	call := func(ctx context.Context, s *sdk.ClientSession, args map[string]string) *sdk.CallToolResult {
		t.Helper()
		raw, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		r, err := s.CallTool(ctx, &sdk.CallToolParams{Name: "code_search", Arguments: json.RawMessage(raw)})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	x := call(ca, a, map[string]string{"query": "Only"})
	y := call(cb, b, map[string]string{"query": "Only", "type": "symbol"})
	if x.IsError || !strings.Contains(codeSymbolText(t, x), "MainOnly") || strings.Contains(codeSymbolText(t, x), "TaskOnly") {
		t.Fatalf("main search error=%v text=%q", x.IsError, codeSymbolText(t, x))
	}
	if y.IsError || !strings.Contains(codeSymbolText(t, y), "TaskOnly") || strings.Contains(codeSymbolText(t, y), "MainOnly") {
		t.Fatalf("task search error=%v text=%q", y.IsError, codeSymbolText(t, y))
	}
	f := call(cb, b, map[string]string{"query": "task-note", "type": "file"})
	if f.IsError || !strings.Contains(codeSymbolText(t, f), "task-note.txt") {
		t.Fatalf("file search error=%v text=%q", f.IsError, codeSymbolText(t, f))
	}
	if err := os.WriteFile(filepath.Join(task, "main.go"), []byte("package demo\nfunc EditedOnly() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	edited := call(cb, b, map[string]string{"query": "EditedOnly"})
	if edited.IsError || !strings.Contains(codeSymbolText(t, edited), "EditedOnly") {
		t.Fatalf("edited error=%v text=%q", edited.IsError, codeSymbolText(t, edited))
	}
	stale := call(cb, b, map[string]string{"query": "TaskOnly"})
	if stale.IsError || codeSymbolText(t, stale) != "" {
		t.Fatalf("stale search error=%v text=%q", stale.IsError, codeSymbolText(t, stale))
	}
	zero := call(cb, b, map[string]string{"query": "EditedOnly", "limit": "0"})
	if zero.IsError || codeSymbolText(t, zero) != "" {
		t.Fatalf("zero limit error=%v text=%q", zero.IsError, codeSymbolText(t, zero))
	}
	for _, args := range []map[string]string{{"query": "x", "type": "knowledge"}, {"query": "x", "type": "all"}, {"query": "x", "type": "bogus"}, {"query": "x", "limit": "-1"}, {"query": "x", "limit": "bad"}, {"query": ""}} {
		r := call(cb, b, args)
		if !r.IsError {
			t.Fatalf("accepted unsupported args=%v output=%q", args, codeSymbolText(t, r))
		}
	}
	local, cl := connectCodeSymbolMCP(t, home, bundles, main, false)
	defer local.Close()
	localList, err := local.ListTools(cl, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range localList.Tools {
		if tool.Name == "code_search" {
			t.Fatal("local MCP exposed search without helper")
		}
	}
}
