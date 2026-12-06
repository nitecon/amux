package amuxruntime

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/storage"
)

func TestNativeFilesystemToolsOverProductionMCP(t *testing.T) {
	writeMCPTestSettings(t, config.Client{GatewayEndpoint: "https://unreachable.example"})
	t.Setenv("AMUX_BUNDLED_DIR", t.TempDir())
	t.Setenv("AMUX_DESKTOP_GUIDANCE", "1")
	checkout, other := t.TempDir(), t.TempDir()
	t.Setenv("AMUX_AGENT_PROJECT", other)
	if err := os.WriteFile(filepath.Join(checkout, "source"), []byte("selected"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, "source"), []byte("other"), 0600); err != nil {
		t.Fatal(err)
	}
	calls := []struct {
		name string
		args map[string]any
	}{
		{"file_ops", map[string]any{"operation": "mkdir", "src": "folder"}},
		{"file_ops", map[string]any{"operation": "copy", "src": "source", "dst": "folder/copied"}},
		{"file_ops", map[string]any{"operation": "move", "src": "folder/copied", "dst": "folder/moved"}},
		{"list", map[string]any{"path": "folder"}},
		{"tree", map[string]any{"depth": 0}},
		{"project_summary", map[string]any{}},
		{"file_ops", map[string]any{"operation": "remove", "src": "folder/moved"}},
		{"file_ops", map[string]any{"operation": "copy", "src": "source"}},
		{"tree", map[string]any{"depth": "bad"}},
	}
	var input, output, diagnostics bytes.Buffer
	enc := json.NewEncoder(&input)
	for _, request := range []any{
		map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{"protocolVersion": "2025-11-25"}},
		map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"},
		map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/list"},
	} {
		if err := enc.Encode(request); err != nil {
			t.Fatal(err)
		}
	}
	for i, call := range calls {
		if err := enc.Encode(map[string]any{"jsonrpc": "2.0", "id": i + 3, "method": "tools/call", "params": map[string]any{"name": call.name, "arguments": call.args}}); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	if err := runMCPIO(ctx, []string{"--directory", checkout}, io.NopCloser(&input), &output, &diagnostics); err != nil {
		t.Fatalf("MCP: %v: %s", err, &diagnostics)
	}
	lines := bytes.Split(bytes.TrimSpace(output.Bytes()), []byte("\n"))
	if len(lines) != len(calls)+2 {
		t.Fatalf("responses: %s", &output)
	}
	var listing struct {
		Result struct{ Tools []storage.TaskTool }
	}
	if err := json.Unmarshal(lines[1], &listing); err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, tool := range listing.Result.Tools {
		if names[tool.Name] {
			t.Fatalf("duplicate %s", tool.Name)
		}
		names[tool.Name] = true
	}
	for _, name := range []string{"tree", "list", "file_ops", "project_summary"} {
		if !names[name] {
			t.Errorf("missing %s", name)
		}
	}
	for i := range calls {
		var response struct {
			Result storage.ToolResult
			Error  *json.RawMessage
		}
		if err := json.Unmarshal(lines[i+2], &response); err != nil {
			t.Fatal(err)
		}
		if i == len(calls)-1 && response.Error != nil {
			continue // The SDK can reject malformed arguments before dispatch.
		}
		if response.Result.IsError != (i >= len(calls)-2) || len(response.Result.Content) != 1 {
			t.Fatalf("call %d: %s", i, lines[i+2])
		}
		if i == 3 && !strings.Contains(response.Result.Content[0].Text, "moved") {
			t.Fatalf("list: %s", lines[i+2])
		}
		if i == 4 && strings.Contains(response.Result.Content[0].Text, "source") {
			t.Fatalf("zero tree depth was not preserved: %s", lines[i+2])
		}
	}
	if _, err := os.Stat(filepath.Join(checkout, "folder", "moved")); !os.IsNotExist(err) {
		t.Fatalf("remove: %v", err)
	}
	if _, err := os.Stat(filepath.Join(other, "folder")); !os.IsNotExist(err) {
		t.Fatalf("wrong checkout modified: %v", err)
	}
}
