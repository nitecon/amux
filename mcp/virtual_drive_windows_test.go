//go:build windows

package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nitecon/amux/config"
)

// The unavailable drive avoids looking up or changing files on a real drive
// root. Each MCP child receives a controlled hidden drive-directory entry.
func TestVirtualDocumentDriveStateRouting(t *testing.T) {
	drives, _, callErr := syscall.NewLazyDLL("kernel32.dll").NewProc("GetLogicalDrives").Call()
	if drives == 0 {
		t.Fatalf("enumerate logical drives: %v", callErr)
	}
	selected, home, empty := t.TempDir(), t.TempDir(), t.TempDir()
	var other string
	for i := 25; i >= 0; i-- {
		drive := fmt.Sprintf("%c:", 'A'+i)
		if drives&(1<<i) == 0 && !strings.EqualFold(drive, filepath.VolumeName(selected)) {
			other = drive
			break
		}
	}
	if other == "" {
		t.Skip("all drive letters are in use")
	}
	if err := config.SaveClient(filepath.Join(home, ".amux", "config.yaml"), config.Client{GatewayEndpoint: "http://127.0.0.1:1", APIKeyEnv: "AMUX_CODE_SYMBOL_TEST_KEY"}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, state, want string
	}{
		{"valid missing target", other + `\owned-fixture`, "knowledge resource lookup requires the agent-tools helper"},
		{"malformed state", "not-an-absolute-drive-path", "invalid current directory for drive"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestMCPCodeSymbolProcess$")
			cmd.Dir = home
			values := map[string]string{
				"AMUX_MCP_CODE_SYMBOL_PROCESS": "1", "AMUX_MCP_CODE_SYMBOL_DIRECTORY": selected,
				"AMUX_MCP_CODE_SYMBOL_NATIVE": "", "AMUX_BUNDLED_DIR": empty,
				"HOME": home, "USERPROFILE": home, "AMUX_CODE_SYMBOL_TEST_KEY": "fixture-key",
			}
			prefix := "=" + other + "="
			for _, entry := range codeSymbolTestEnvironment(values) {
				if len(entry) < len(prefix) || !strings.EqualFold(entry[:len(prefix)], prefix) {
					cmd.Env = append(cmd.Env, entry)
				}
			}
			cmd.Env = append(cmd.Env, prefix+tc.state)
			client := sdk.NewClient(&sdk.Implementation{Name: "amux-drive-routing-test", Version: "1"}, nil)
			session, err := client.Connect(ctx, &sdk.CommandTransport{Command: cmd}, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close()
			for _, name := range []string{"code_read", "doc_outline", "doc_section"} {
				values := map[string]string{"file": other + "missing"}
				if name == "doc_section" {
					values["section"] = "section"
				}
				args, err := json.Marshal(values)
				if err != nil {
					t.Fatal(err)
				}
				result, err := session.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: json.RawMessage(args)})
				if err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				text := codeSymbolText(t, result)
				if !result.IsError || !strings.Contains(text, tc.want) || tc.name == "malformed state" && strings.Contains(text, "requires the agent-tools helper") {
					t.Fatalf("%s error=%v text=%q, want %q", name, result.IsError, text, tc.want)
				}
			}
		})
	}
}
