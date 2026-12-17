package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/storage"
)

func TestFilesystemToolArgumentsAndDefaults(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "visible"), []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".hidden"), []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, args string
		fail       bool
		contains   string
	}{
		{"list", `{}`, false, "visible"},
		{"list", `{"show_hidden":true}`, false, ".hidden"},
		{"tree", `{"depth":0,"max_files":0}`, false, ""},
		{"tree", `{"depth":null}`, false, "visible"},
		{"project_summary", `{}`, false, "Files:"},
		{"tree", `{"depth":"3"}`, true, ""},
		{"tree", `{"depth":-1}`, true, ""},
		{"list", `{"sizes":"true"}`, true, ""},
		{"list", `[]`, true, ""},
		{"file_ops", `{}`, true, ""},
		{"file_ops", `{"operation":"copy","src":"visible"}`, true, ""},
		{"file_ops", `{"operation":"bad","src":"visible"}`, true, ""},
		{"file_ops", `{"operation":"remove","src":""}`, true, ""},
		{"file_ops", `{"operation":"copy","src":"visible","dst":""}`, true, ""},
	} {
		got := callFilesystemTool(context.Background(), dir, tc.name, json.RawMessage(tc.args))
		if got.IsError != tc.fail || len(got.Content) != 1 || !strings.Contains(got.Content[0].Text, tc.contains) {
			t.Errorf("%s %s: %+v", tc.name, tc.args, got)
		}
	}
	if content, err := os.ReadFile(filepath.Join(dir, "visible")); err != nil || string(content) != "data" {
		t.Fatalf("invalid mutation changed checkout content: %q %v", content, err)
	}
}

func TestPinnedVirtualDocumentMCPFallback(t *testing.T) {
	binaryDir := pinnedBundleContractDirectory(t)
	binary := filepath.Join(binaryDir, bundledToolFileName("agent-tools"))
	root, home := t.TempDir(), t.TempDir()
	if err := config.SaveClient(filepath.Join(home, ".amux", "config.yaml"), config.Client{GatewayEndpoint: "https://gateway.example", APIKeyEnv: "GATEWAY_API_KEY"}); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".agents", "knowledge"), 0700); err != nil {
		t.Fatal(err)
	}
	doc := "---\ntype: Service\ntitle: Checkout Service\nx-custom: kept\n---\n# Checkout Service\n\n## Details\nVirtual content.\n"
	if err := os.WriteFile(filepath.Join(root, ".agents", "knowledge", "service.md"), []byte(doc), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".agents", "knowledge", "dangling.md"), []byte("---\ntype: Service\ntitle: Dangling Target\n---\n# Dangling Target\nResource body.\n"), 0600); err != nil {
		t.Fatal(err)
	}
	env := append(pinnedBundleContractEnvironment(home), "AGENT_MEMORY_GATEWAY_AUTO_SYNC=false", "XDG_CACHE_HOME="+home)
	git := exec.Command("git", "init", "-q")
	git.Dir = root
	git.Env = env
	if out, err := git.CombinedOutput(); err != nil {
		t.Fatalf("git init: %s %v", out, err)
	}
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(binary, args...)
		cmd.Dir = root
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("reference %v: %q %v", args, out, err)
		}
		return string(out)
	}
	run("okf", "import", ".agents/knowledge")
	fields := strings.Fields(run("search", "Checkout", "--type", "knowledge"))
	if len(fields) < 3 || !strings.HasPrefix(fields[2], "okf://") {
		t.Fatalf("search fields=%q", fields)
	}
	uri := fields[2]
	type call struct {
		name     string
		args     map[string]string
		expected string
	}
	calls := []call{
		{"code_read", map[string]string{"file": uri}, run("read", uri)},
		{"code_read", map[string]string{"file": "service.md"}, run("read", "service.md")},
		{"code_read", map[string]string{"file": "Checkout Service", "lines": "2:5"}, run("read", "--lines=2:5", "Checkout Service")},
		{"doc_outline", map[string]string{"file": uri}, run("doc", "outline", uri)},
		{"doc_section", map[string]string{"file": "Checkout Service", "section": "Details"}, run("doc", "section", "Checkout Service", "Details")},
	}
	if err := os.Symlink("missing-target", filepath.Join(root, "Dangling Target")); err == nil {
		calls = append(calls, call{"code_read", map[string]string{"file": "Dangling Target"}, run("read", "Dangling Target")})
	} else {
		t.Logf("dangling symlink fixture unavailable: %v", err)
	}
	var requests []string
	for i, c := range calls {
		raw, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": i + 1, "method": "tools/call", "params": map[string]any{"name": c.name, "arguments": c.args}})
		if err != nil {
			t.Fatal(err)
		}
		requests = append(requests, string(raw))
	}
	overrides := []string{"HOME=" + home, "USERPROFILE=" + home, "XDG_CONFIG_HOME=" + home, "XDG_DATA_HOME=" + home, "XDG_CACHE_HOME=" + home, "APPDATA=" + home, "AGENT_TOOLS_STATE_DIR=" + filepath.Join(home, "tools-state"), "AGENT_MEMORY_DIR=" + filepath.Join(home, "memory-state"), "AGENT_MEMORY_GATEWAY_AUTO_SYNC=false"}
	output := runPinnedBundledMCPStdio(t, binaryDir, root, overrides, requests...)
	lines := bytes.Split(bytes.TrimSpace(output), []byte("\n"))
	if len(lines) != len(calls) {
		t.Fatalf("responses=%s", output)
	}
	for i, c := range calls {
		var response struct {
			Result storage.ToolResult `json:"result"`
		}
		if err := json.Unmarshal(lines[i], &response); err != nil || response.Result.IsError || len(response.Result.Content) != 1 || response.Result.Content[0].Text != c.expected {
			t.Fatalf("%s args=%v got=%s want=%q err=%v", c.name, c.args, lines[i], c.expected, err)
		}
	}
	// A real file with the same title must win over the stored resource.
	if err := os.WriteFile(filepath.Join(root, "Checkout Service"), []byte("# Physical file\n"), 0600); err != nil {
		t.Fatal(err)
	}
	collision := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"code_read","arguments":{"file":"Checkout Service"}}}`
	missing := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"code_read","arguments":{"file":"missing-resource-xyz"}}}`
	output = runPinnedBundledMCPStdio(t, binaryDir, root, overrides, collision, missing)
	lines = bytes.Split(bytes.TrimSpace(output), []byte("\n"))
	if len(lines) != 2 {
		t.Fatalf("collision responses=%s", output)
	}
	var a, b struct {
		Result storage.ToolResult `json:"result"`
	}
	if err := json.Unmarshal(lines[0], &a); err != nil || a.Result.IsError || len(a.Result.Content) != 1 || a.Result.Content[0].Text != "# Physical file\n" {
		t.Fatalf("collision=%s err=%v", lines[0], err)
	}
	if err := json.Unmarshal(lines[1], &b); err != nil || !b.Result.IsError || len(b.Result.Content) != 1 || !strings.Contains(b.Result.Content[0].Text, "was not found") {
		t.Fatalf("missing=%s err=%v", lines[1], err)
	}
}

func TestVirtualDocumentMissingHelperAndExistingDirectory(t *testing.T) {
	root, home, empty := t.TempDir(), t.TempDir(), t.TempDir()
	if err := config.SaveClient(filepath.Join(home, ".amux", "config.yaml"), config.Client{GatewayEndpoint: "http://127.0.0.1:1", APIKeyEnv: "AMUX_CODE_SYMBOL_TEST_KEY"}); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "existing"), 0700); err != nil {
		t.Fatal(err)
	}
	session, ctx := connectCodeSymbolMCP(t, home, empty, root, false)
	defer session.Close()
	call := func(ctx context.Context, name, path string) *sdk.CallToolResult {
		t.Helper()
		args, err := json.Marshal(map[string]string{"file": path, "section": "section"})
		if err != nil {
			t.Fatal(err)
		}
		result, err := session.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: json.RawMessage(args)})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	for _, name := range []string{"code_read", "doc_outline", "doc_section"} {
		missing := call(ctx, name, "missing-resource")
		if !missing.IsError || !strings.Contains(codeSymbolText(t, missing), "was not found") {
			t.Fatalf("%s missing error=%v text=%q", name, missing.IsError, codeSymbolText(t, missing))
		}
		directory := call(ctx, name, "existing")
		if !directory.IsError || strings.Contains(codeSymbolText(t, directory), "requires the agent-tools helper") {
			t.Fatalf("%s directory error=%v text=%q", name, directory.IsError, codeSymbolText(t, directory))
		}
	}
	if err := os.MkdirAll(filepath.Join(root, "branch", "nested"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "branch", "only.txt"), []byte("branch file\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("branch", "nested"), filepath.Join(root, "alias")); err == nil && runtime.GOOS != "windows" {
		result := call(ctx, "code_read", "alias/../only.txt")
		if result.IsError || codeSymbolText(t, result) != "branch file\n" {
			t.Fatalf("symlink parent error=%v text=%q", result.IsError, codeSymbolText(t, result))
		}
	} else {
		t.Logf("Unix symlink semantics fixture unavailable: %v", err)
	}
	if runtime.GOOS != "windows" {
		missingParent := call(ctx, "code_read", "missing/../existing")
		if !missingParent.IsError || !strings.Contains(codeSymbolText(t, missingParent), "was not found") {
			t.Fatalf("missing parent error=%v text=%q", missingParent.IsError, codeSymbolText(t, missingParent))
		}
	}
}
