package mcp

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nitecon/amux/config"
)

func TestMemoryOKFValidateMCPWithoutHelpers(t *testing.T) {
	home, checkout, bundles := t.TempDir(), t.TempDir(), t.TempDir()
	if err := config.SaveClient(filepath.Join(home, ".amux", "config.yaml"), config.Client{GatewayEndpoint: "http://127.0.0.1:1", APIKeyEnv: "AMUX_CODE_SYMBOL_TEST_KEY"}); err != nil {
		t.Fatal(err)
	}
	session, ctx := connectCodeSymbolMCP(t, home, bundles, checkout, false)
	defer session.Close()
	list, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, tool := range list.Tools {
		if tool.Name == "memory_okf_validate" {
			found = true
		}
	}
	if !found {
		t.Fatal("memory_okf_validate missing")
	}
	for _, tc := range []struct{ content, want string }{{"---\ntype: Decision\n---\nbody\n", `<result status="okf_valid" diagnostics="0"/>`}, {"---\ntype: Test\ntimestamp: now\n---\n# Citations\n", `<result status="okf_valid" diagnostics="2"/>`}} {
		result := callMemoryOKFMCP(t, ctx, session, map[string]any{"content": tc.content})
		if result.IsError || codeSymbolText(t, result) != tc.want {
			t.Fatalf("result error=%v text=%q", result.IsError, codeSymbolText(t, result))
		}
	}
	for _, args := range []map[string]any{{"content": "---\ntype: ''\n---\nbody\n"}, {}, {"content": 42}} {
		result := callMemoryOKFMCP(t, ctx, session, args)
		if !result.IsError {
			t.Fatalf("accepted %v: %q", args, codeSymbolText(t, result))
		}
	}
	entries, err := os.ReadDir(checkout)
	if err != nil || len(entries) != 0 {
		t.Fatalf("checkout changed: %v %v", entries, err)
	}
}

func callMemoryOKFMCP(t *testing.T, ctx context.Context, session *sdk.ClientSession, args map[string]any) *sdk.CallToolResult {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	result, err := session.CallTool(ctx, &sdk.CallToolParams{Name: "memory_okf_validate", Arguments: json.RawMessage(raw)})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestPinnedMemoryOKFValidateMCP(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_MEMORY")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_MEMORY not set")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	checkout := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "serve")
	cmd.Dir = checkout
	cmd.Env = []string{"PATH=", "HOME=" + home, "USERPROFILE=" + home, "APPDATA=" + home, "LOCALAPPDATA=" + home, "XDG_CONFIG_HOME=" + home, "XDG_DATA_HOME=" + home, "XDG_CACHE_HOME=" + home, "TMPDIR=" + home, "TMP=" + home, "TEMP=" + home, "AGENT_MEMORY_DIR=" + filepath.Join(home, "memory"), "AGENT_MEMORY_GATEWAY_URL=http://127.0.0.1:1", "AGENT_MEMORY_GATEWAY_API_KEY=private-fixture", "AGENT_MEMORY_GATEWAY_AUTO_SYNC=0", "AGENT_MEMORY_GATEWAY_OKF=0", "AGENT_MEMORY_NO_UPDATE=1", "HF_HUB_OFFLINE=1", "HTTP_PROXY=http://127.0.0.1:1", "HTTPS_PROXY=http://127.0.0.1:1", "ALL_PROXY=http://127.0.0.1:1", "NO_PROXY=127.0.0.1,localhost,::1"}
	if systemRoot := os.Getenv("SystemRoot"); systemRoot != "" {
		cmd.Env = append(cmd.Env, "SystemRoot="+systemRoot)
	}
	client := sdk.NewClient(&sdk.Implementation{Name: "memory-okf-reference", Version: "1"}, nil)
	session, err := client.Connect(ctx, &sdk.CommandTransport{Command: cmd}, &sdk.ClientSessionOptions{ProtocolVersion: "2024-11-05"})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	for _, doc := range []string{"---\ntype: Decision\n---\nbody\n", "---\ntype: Test\ntimestamp: now\n---\n# Citations\n"} {
		ref := callMemoryOKFMCP(t, ctx, session, map[string]any{"content": doc})
		native := callMemoryOKFValidate(ctx, mustMemoryOKFArgs(t, doc))
		if ref.IsError || native.IsError || len(native.Content) != 1 || codeSymbolText(t, ref) != native.Content[0].Text {
			t.Fatalf("reference=%q native=%+v", codeSymbolText(t, ref), native)
		}
	}
	invalid := "---\ntype: ''\n---\nbody\n"
	ref := callMemoryOKFMCP(t, ctx, session, map[string]any{"content": invalid})
	native := callMemoryOKFValidate(ctx, mustMemoryOKFArgs(t, invalid))
	if ref.IsError || !strings.Contains(codeSymbolText(t, ref), `status="error"`) || !native.IsError {
		t.Fatalf("invalid reference=%v %q native=%+v", ref.IsError, codeSymbolText(t, ref), native)
	}
}
func mustMemoryOKFArgs(t *testing.T, doc string) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(map[string]string{"content": doc})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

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
