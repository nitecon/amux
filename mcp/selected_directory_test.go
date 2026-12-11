package mcp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nitecon/amux/config"
)

func TestMCPSelectedDirectoryUsesFilesystemTarget(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix component-order semantics")
	}
	root, home := t.TempDir(), t.TempDir()
	if err := config.SaveClient(filepath.Join(home, ".amux", "config.yaml"), config.Client{GatewayEndpoint: "https://gateway.example", APIKeyEnv: "AMUX_CODE_SYMBOL_TEST_KEY"}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"selected", "actual/sub"} {
		if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(path)), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for name, body := range map[string]string{"selected/marker.txt": "wrong checkout\n", "actual/marker.txt": "selected target\n"} {
		if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(name)), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(root, "actual", "sub"), filepath.Join(root, "selected", "alias")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	session, ctx := connectCodeSymbolMCP(t, home, t.TempDir(), filepath.Join(root, "selected")+"/alias/..", false)
	defer session.Close()
	result, err := session.CallTool(ctx, &sdk.CallToolParams{Name: "code_read", Arguments: json.RawMessage(`{"file":"marker.txt"}`)})
	if err != nil {
		t.Fatal(err)
	}
	text := codeSymbolText(t, result)
	if result.IsError || text != "selected target\n" {
		t.Fatalf("text=%q error=%v", text, result.IsError)
	}
}
