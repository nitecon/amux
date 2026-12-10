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

func TestNativeCheckoutToolsOverProductionMCPWithoutHelpers(t *testing.T) {
	writeMCPTestSettings(t, config.Client{GatewayEndpoint: "https://unreachable.example"})
	t.Setenv("AMUX_BUNDLED_DIR", t.TempDir())
	t.Setenv("AMUX_DESKTOP_GUIDANCE", "1")
	checkout := t.TempDir()
	name := "-literal $(touch not-a-command).md"
	if err := os.WriteFile(filepath.Join(checkout, name), []byte("# Top\r\n## Section\r\nselected worktree\r\n"), 0600); err != nil {
		t.Fatal(err)
	}
	other := t.TempDir()
	if err := os.WriteFile(filepath.Join(other, name), []byte("wrong checkout"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(checkout, "code.go"), []byte("package selected\nfunc WorktreeOnly() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, "code.go"), []byte("package other\nfunc Wrong() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AMUX_AGENT_PROJECT", other)
	requests := []any{
		map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{"protocolVersion": "2025-11-25", "clientInfo": map[string]string{"name": "native-checkout-test", "version": "1"}, "capabilities": map[string]any{}}},
		map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"},
		map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/list"},
	}
	for i, call := range []struct {
		name string
		args map[string]string
	}{
		{"code_read", map[string]string{"file": name, "lines": "3"}},
		{"doc_outline", map[string]string{"file": name}},
		{"doc_section", map[string]string{"file": name, "section": "section"}},
		{"code_read", map[string]string{"file": name, "lines": "3:1"}},
		{"code_symbols", map[string]string{"file": "code.go"}},
		{"code_symbol", map[string]string{"name": "WorktreeOnly", "file": "code.go"}},
	} {
		requests = append(requests, map[string]any{"jsonrpc": "2.0", "id": i + 3, "method": "tools/call", "params": map[string]any{"name": call.name, "arguments": call.args}})
	}
	var input, output, diagnostics bytes.Buffer
	for _, request := range requests {
		if err := json.NewEncoder(&input).Encode(request); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	if err := runMCPIO(ctx, []string{"--directory", checkout}, io.NopCloser(&input), &output, &diagnostics); err != nil {
		t.Fatalf("production MCP: %v (%s)", err, &diagnostics)
	}
	lines := bytes.Split(bytes.TrimSpace(output.Bytes()), []byte("\n"))
	if len(lines) != 8 {
		t.Fatalf("expected initialize/list/six calls, got %d: %s", len(lines), &output)
	}
	var listed struct {
		Result struct{ Tools []storage.TaskTool }
	}
	if err := json.Unmarshal(lines[1], &listed); err != nil {
		t.Fatal(err)
	}
	wantTools := map[string]bool{
		"build_index": true, "search_symbols": true, "knowledge_refs": true, "memory_projects": true,
		"code_search": true, "knowledge_get": true, "knowledge_graph": true,
		"memory_get": true, "memory_search": true, "memory_store": true, "memory_update": true,
		"memory_context": true, "memory_recall": true, "memory_forget": true, "memory_move": true, "memory_copy": true,
		"memory_forget_query": true,
		"memory_prune": true, "memory_okf_get": true, "memory_okf_list": true, "memory_okf_graph": true, "memory_okf_put": true,
		"code_read": true, "code_symbol": true, "code_symbols": true,
		"doc_outline": true, "doc_section": true, "file_ops": true, "find_files": true,
		"grep": true, "list": true, "memory_okf_validate": true, "okf_validate": true,
		"project_summary": true, "sed": true, "tree": true,
	}
	for _, tool := range listed.Result.Tools {
		if !wantTools[tool.Name] {
			t.Fatalf("unexpected or duplicate helper-free tool %q", tool.Name)
		}
		delete(wantTools, tool.Name)
	}
	if len(wantTools) != 0 {
		t.Fatalf("helper-free catalog missing tools: %v", wantTools)
	}
	for i, want := range []string{"selected worktree\r\n", "# Top (L1)\n  ## Section (L2)\n", "## Section\nselected worktree\n"} {
		var response struct{ Result storage.ToolResult }
		if err := json.Unmarshal(lines[i+2], &response); err != nil || response.Result.IsError || len(response.Result.Content) != 1 || response.Result.Content[0].Text != want {
			t.Fatalf("native call: %s, want %q (%v)", lines[i+2], want, err)
		}
	}
	var failed struct{ Result storage.ToolResult }
	if err := json.Unmarshal(lines[5], &failed); err != nil || !failed.Result.IsError || !strings.Contains(failed.Result.Content[0].Text, "end is before start") {
		t.Fatalf("invalid range: %s (%v)", lines[5], err)
	}
	var symbols struct{ Result storage.ToolResult }
	if err := json.Unmarshal(lines[6], &symbols); err != nil || symbols.Result.IsError || len(symbols.Result.Content) != 1 || !strings.Contains(symbols.Result.Content[0].Text, "WorktreeOnly") || strings.Contains(symbols.Result.Content[0].Text, "Wrong") {
		t.Fatalf("symbols used the wrong checkout: %s (%v)", lines[6], err)
	}
	var symbol struct{ Result storage.ToolResult }
	if err := json.Unmarshal(lines[7], &symbol); err != nil || symbol.Result.IsError || len(symbol.Result.Content) != 1 || !strings.Contains(symbol.Result.Content[0].Text, "WorktreeOnly") || strings.Contains(symbol.Result.Content[0].Text, "Wrong") {
		t.Fatalf("code_symbol used the wrong checkout: %s (%v)", lines[7], err)
	}
	if _, err := os.Stat(filepath.Join(checkout, "not-a-command")); !os.IsNotExist(err) {
		t.Fatalf("literal filename executed: %v", err)
	}
}
