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
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	"github.com/nitecon/amux/storage"
)

func TestNativeCodeSymbolMCPUsesBoundCheckoutWithoutHelpers(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git unavailable")
	}
	ctx := context.Background()
	root, task := symbolMCPWorktrees(t)
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "gateway.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	remote := "github.com/example/demo"
	if err := store.InsertProject(ctx, storage.Project{Ident: "demo", ChannelName: "demo", Kind: "repo", CanonicalRemote: &remote}); err != nil {
		t.Fatal(err)
	}
	handler, err := gateway.NewHandler(store, "code-symbol-test-secret")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())

	home := t.TempDir()
	if err := config.SaveClient(filepath.Join(home, ".amux", "config.yaml"), config.Client{GatewayEndpoint: server.URL, APIKeyEnv: "AMUX_CODE_SYMBOL_TEST_KEY"}); err != nil {
		t.Fatal(err)
	}
	emptyBundleDir := t.TempDir()

	mainSession, mainCtx := connectCodeSymbolMCP(t, home, emptyBundleDir, root, true)
	tools, err := mainSession.ListTools(mainCtx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var schema map[string]any
	var description string
	for _, tool := range tools.Tools {
		if tool.Name == "code_symbol" {
			description = tool.Description
			inputSchema, err := json.Marshal(tool.InputSchema)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(inputSchema, &schema); err != nil {
				t.Fatal(err)
			}
		}
	}
	if schema == nil {
		t.Fatal("helper-free gateway-bound MCP did not expose code_symbol")
	}
	if !strings.Contains(description, "gateway-bound session") || !strings.Contains(description, "in local MCP, provide file") {
		t.Fatalf("code_symbol description=%q, want bound lookup and local file contract", description)
	}
	props, ok := schema["properties"].(map[string]any)
	if !ok || props["name"] == nil || props["file"] == nil {
		t.Fatalf("code_symbol schema properties=%v, want required name and optional file", schema["properties"])
	}
	required, ok := schema["required"].([]any)
	if !ok || len(required) != 1 || required[0] != "name" {
		t.Fatalf("code_symbol required=%v, want only name", schema["required"])
	}

	result := callCodeSymbolMCP(t, mainCtx, mainSession, map[string]string{"name": "Shared"})
	if result.IsError || !strings.Contains(codeSymbolText(t, result), `return "main"`) {
		t.Fatalf("main checkout code_symbol result error=%v text=%q", result.IsError, codeSymbolText(t, result))
	}
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package demo\nfunc Shared() string { return \"edited\" }\n"), 0600); err != nil {
		t.Fatal(err)
	}
	result = callCodeSymbolMCP(t, mainCtx, mainSession, map[string]string{"name": "Shared"})
	if result.IsError || !strings.Contains(codeSymbolText(t, result), `return "edited"`) {
		t.Fatalf("edited main checkout result error=%v text=%q", result.IsError, codeSymbolText(t, result))
	}
	missing := callCodeSymbolMCP(t, mainCtx, mainSession, map[string]string{"name": "MissingFromCheckout"})
	if !missing.IsError || !strings.Contains(codeSymbolText(t, missing), "not found in current checkout") || strings.Contains(codeSymbolText(t, missing), "agent-tools index") {
		t.Fatalf("missing symbol result error=%v text=%q", missing.IsError, codeSymbolText(t, missing))
	}
	mainSession.Close()
	taskSession, taskCtx := connectCodeSymbolMCP(t, home, emptyBundleDir, task, true)
	result = callCodeSymbolMCP(t, taskCtx, taskSession, map[string]string{"name": "Shared"})
	if result.IsError || !strings.Contains(codeSymbolText(t, result), `return "task"`) {
		t.Fatalf("task checkout result error=%v text=%q", result.IsError, codeSymbolText(t, result))
	}

	taskSession.Close()
	localSession, localCtx := connectCodeSymbolMCP(t, home, emptyBundleDir, root, false)
	result = callCodeSymbolMCP(t, localCtx, localSession, map[string]string{"name": "Shared", "file": "main.go"})
	if result.IsError || !strings.Contains(codeSymbolText(t, result), `return "edited"`) {
		t.Fatalf("local explicit-file result error=%v text=%q", result.IsError, codeSymbolText(t, result))
	}
	localMissingFile := callCodeSymbolMCP(t, localCtx, localSession, map[string]string{"name": "Shared"})
	if !localMissingFile.IsError || !strings.Contains(codeSymbolText(t, localMissingFile), "requires file when MCP is not gateway-bound") {
		t.Fatalf("local missing-file result error=%v text=%q", localMissingFile.IsError, codeSymbolText(t, localMissingFile))
	}
}

func symbolMCPWorktrees(t *testing.T) (string, string) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "main")
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	git := func(directory string, args ...string) {
		t.Helper()
		command := exec.Command("git", append([]string{"-C", directory}, args...)...)
		command.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid", "GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid")
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s (%v)", args, output, err)
		}
	}
	git(root, "init", "-q")
	git(root, "config", "user.name", "Fixture")
	git(root, "config", "user.email", "fixture@example.invalid")
	git(root, "remote", "add", "origin", "https://github.com/example/demo")
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package demo\nfunc Shared() string { return \"main\" }\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git(root, "add", ".")
	git(root, "commit", "-qm", "main fixture")
	task := filepath.Join(t.TempDir(), "task")
	git(root, "worktree", "add", "-qb", "task", task, "HEAD")
	if err := os.WriteFile(filepath.Join(task, "main.go"), []byte("package demo\nfunc Shared() string { return \"task\" }\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return root, task
}

func connectCodeSymbolMCP(t *testing.T, home, bundleDirectory, directory string, native bool) (*sdk.ClientSession, context.Context) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestMCPCodeSymbolProcess$")
	command.Dir = home
	values := map[string]string{
		"AMUX_MCP_CODE_SYMBOL_PROCESS":   "1",
		"AMUX_MCP_CODE_SYMBOL_DIRECTORY": directory,
		"AMUX_MCP_CODE_SYMBOL_NATIVE":    "",
		"AMUX_BUNDLED_DIR":               bundleDirectory,
		"HOME":                           home,
		"USERPROFILE":                    home,
		"AMUX_CODE_SYMBOL_TEST_KEY":      "code-symbol-test-secret",
	}
	if native {
		values["AMUX_MCP_CODE_SYMBOL_NATIVE"] = "1"
	}
	command.Env = codeSymbolTestEnvironment(values)
	client := sdk.NewClient(&sdk.Implementation{Name: "amux-code-symbol-test", Version: "1"}, nil)
	session, err := client.Connect(ctx, &sdk.CommandTransport{Command: command}, nil)
	if err != nil {
		cancel()
		t.Fatalf("connect helper-free MCP for %s: %v", directory, err)
	}
	t.Cleanup(func() { _ = session.Close(); cancel() })
	return session, ctx
}

func callCodeSymbolMCP(t *testing.T, ctx context.Context, session *sdk.ClientSession, args map[string]string) *sdk.CallToolResult {
	t.Helper()
	data, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	result, err := session.CallTool(ctx, &sdk.CallToolParams{Name: "code_symbol", Arguments: json.RawMessage(data)})
	if err != nil {
		t.Fatalf("call code_symbol: %v", err)
	}
	return result
}

func codeSymbolText(t *testing.T, result *sdk.CallToolResult) string {
	t.Helper()
	if len(result.Content) != 1 {
		t.Fatalf("code_symbol returned %d content blocks", len(result.Content))
	}
	content, ok := result.Content[0].(*sdk.TextContent)
	if !ok {
		t.Fatalf("code_symbol content type is %T, want text", result.Content[0])
	}
	return content.Text
}

func codeSymbolTestEnvironment(values map[string]string) []string {
	blocked := map[string]bool{
		"AMUX_MCP_PROCESS_TEST": true, "AMUX_MCP_CODE_SYMBOL_PROCESS": true,
		"AMUX_MCP_CODE_SYMBOL_DIRECTORY": true, "AMUX_MCP_CODE_SYMBOL_NATIVE": true,
		"AMUX_BUNDLED_DIR": true, "HOME": true, "USERPROFILE": true,
		"AMUX_CODE_SYMBOL_TEST_KEY": true,
	}
	env := make([]string, 0, len(os.Environ())+len(values))
	for _, item := range os.Environ() {
		key, _, _ := strings.Cut(item, "=")
		if !blocked[key] {
			env = append(env, item)
		}
	}
	for key, value := range values {
		env = append(env, key+"="+value)
	}
	return env
}

func TestMCPCodeSymbolProcess(t *testing.T) {
	if os.Getenv("AMUX_MCP_CODE_SYMBOL_PROCESS") != "1" {
		return
	}
	directory := os.Getenv("AMUX_MCP_CODE_SYMBOL_DIRECTORY")
	native := os.Getenv("AMUX_MCP_CODE_SYMBOL_NATIVE") == "1"
	binding := Binding{Directory: &directory, Native: native}
	if native {
		binding.Project = "demo"
		binding.ConversationID = "aaaaaaaa-0000-4000-8000-000000000001"
		binding.Origin.SessionID = "aaaaaaaa-0000-4000-8000-000000000002"
		binding.Origin.InstanceID = "aaaaaaaa-0000-4000-8000-000000000003"
		binding.Origin.Provider = "codex"
		binding.Origin.OS = "linux"
	}
	if err := Start(context.Background(), &sdk.StdioTransport{}, binding); err != nil {
		_, _ = os.Stderr.WriteString(err.Error() + "\n")
		os.Exit(1)
	}
	os.Exit(0)
}
