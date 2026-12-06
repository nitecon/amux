package mcp

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nitecon/amux/config"
)

func TestOKFValidateMCPUsesSelectedCheckoutWithoutHelpers(t *testing.T) {
	first, second, home, bundles := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	if err := config.SaveClient(filepath.Join(home, ".amux", "config.yaml"), config.Client{GatewayEndpoint: "http://127.0.0.1:1", APIKeyEnv: "AMUX_CODE_SYMBOL_TEST_KEY"}); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{first, second} {
		if err := os.Mkdir(filepath.Join(dir, "bundle"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		filepath.Join(first, "bundle", "note.md"):   "---\ntype: Service\n---\n# First\n",
		filepath.Join(second, "bundle", "note.md"):  "---\ntype: Service\n---\n# Second\n[missing](missing.md)\n",
		filepath.Join(second, "bundle", "other.md"): "---\ntype: Note\n---\n# Other\n",
	}
	for path, body := range files {
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	a, ca := connectCodeSymbolMCP(t, home, bundles, first, false)
	defer a.Close()
	b, cb := connectCodeSymbolMCP(t, home, bundles, second, false)
	defer b.Close()
	listed, err := a.ListTools(ca, nil)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, tool := range listed.Tools {
		if tool.Name == "okf_validate" {
			found = true
		}
	}
	if !found {
		t.Fatal("okf_validate missing without helper")
	}
	call := func(ctx context.Context, s *sdk.ClientSession, args any) *sdk.CallToolResult {
		t.Helper()
		raw, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		r, err := s.CallTool(ctx, &sdk.CallToolParams{Name: "okf_validate", Arguments: json.RawMessage(raw)})
		if err != nil {
			t.Fatalf("call: %v", err)
		}
		return r
	}
	x := call(ca, a, map[string]any{"path": "bundle"})
	y := call(cb, b, map[string]any{"path": "bundle"})
	if x.IsError || codeSymbolText(t, x) != "OKF 0.2: 1 concepts, 0 diagnostics\n" {
		t.Fatalf("first error=%v text=%q", x.IsError, codeSymbolText(t, x))
	}
	if y.IsError || !strings.Contains(codeSymbolText(t, y), "OKF 0.2: 2 concepts, 1 diagnostics\n") || !strings.Contains(codeSymbolText(t, y), "broken-link") {
		t.Fatalf("second error=%v text=%q", y.IsError, codeSymbolText(t, y))
	}
	for _, args := range []any{map[string]any{}, map[string]any{"path": ""}, map[string]any{"path": "missing"}, map[string]any{"path": 1}} {
		result := call(ca, a, args)
		if !result.IsError {
			t.Fatalf("accepted args=%v result=%+v", args, result)
		}
	}
}
