package mcp

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/storage"
	_ "modernc.org/sqlite"
)

// This opt-in check uses the checksum-verified release artifacts fetched by
// amux-release tools. Ordinary test runs do not execute installed tools.
func TestPinnedBundledToolCommandsAndOptionsExist(t *testing.T) {
	directory := pinnedBundleContractDirectory(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	home := t.TempDir()
	for _, tool := range bundledToolCatalog {
		t.Run(tool.Name, func(t *testing.T) {
			binary := bundledToolFileName(tool.Binary)
			command := exec.CommandContext(ctx, filepath.Join(directory, binary), append(append([]string(nil), tool.Command...), "--help")...)
			command.Dir = home
			command.Env = pinnedBundleContractEnvironment(home)
			output, err := command.CombinedOutput()
			if err != nil {
				t.Fatalf("pinned %s %v --help failed: %v: %s", binary, tool.Command, err, output)
			}
			words := strings.FieldsFunc(string(output), func(r rune) bool {
				return r == ',' || r == ' ' || r == '\n' || r == '\r' || r == '\t'
			})
			for _, argument := range tool.Args {
				if argument.Kind != bundledOption {
					continue
				}
				// Explicit scope on these native adapters is an Amux extension;
				// the pinned helper's search/get/update CLI has no --scope.
				if argument.Name == "scope" && (tool.Name == "memory_search" || tool.Name == "memory_get" || tool.Name == "memory_update") {
					continue
				}
				found := false
				for _, word := range words {
					if word == argument.Flag {
						found = true
						break
					}
				}
				if !found {
					t.Errorf("pinned %s %v help omits %s", binary, tool.Command, argument.Flag)
				}
			}
		})
	}
}

func TestPinnedMemoryContextOptionsExist(t *testing.T) {
	directory := pinnedBundleContractDirectory(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	home := t.TempDir()
	var spec bundledToolSpec
	for _, candidate := range memoryExtraSpecs {
		if candidate.Name == "memory_context" {
			spec = candidate
			break
		}
	}
	if spec.Binary == "" || len(spec.Command) == 0 {
		t.Fatal("memory_context has no pinned command contract")
	}
	command := exec.CommandContext(ctx, filepath.Join(directory, bundledToolFileName(spec.Binary)), append(append([]string(nil), spec.Command...), "--help")...)
	command.Dir = home
	command.Env = pinnedBundleContractEnvironment(home)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("pinned memory context help: %v: %s", err, output)
	}
	words := strings.FieldsFunc(string(output), func(r rune) bool { return r == ',' || r == ' ' || r == '\n' || r == '\r' || r == '\t' })
	for _, name := range []string{"limit", "only", "no_project_boost"} {
		var flag string
		for _, arg := range spec.Args {
			if arg.Name == name {
				flag = arg.Flag
				break
			}
		}
		if flag == "" {
			t.Fatalf("memory_context missing source option mapping for %s", name)
		}
		found := false
		for _, word := range words {
			found = found || word == flag
		}
		if !found {
			t.Errorf("pinned memory context help omits %s", flag)
		}
	}
}

func pinnedBundleContractDirectory(t *testing.T) string {
	t.Helper()
	directory := os.Getenv("AMUX_BUNDLED_CONTRACT_DIR")
	if directory == "" {
		t.Skip("set AMUX_BUNDLED_CONTRACT_DIR to the verified release-artifact directory")
	}
	if !filepath.IsAbs(directory) {
		workingDirectory, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		repositoryRoot, err := filepath.Abs(filepath.Join(workingDirectory, ".."))
		if err != nil {
			t.Fatal(err)
		}
		directory = filepath.Join(repositoryRoot, directory)
	}
	directory, err := filepath.Abs(directory)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(directory)
	if err != nil || !info.IsDir() {
		t.Fatalf("pinned bundle directory %q is unavailable", directory)
	}
	return directory
}

func pinnedBundleContractEnvironment(home string) []string {
	return []string{
		// These checks exercise pinned tool commands, not startup memory recall.
		"AMUX_DESKTOP_GUIDANCE=1",
		"PATH=" + os.Getenv("PATH"), "HOME=" + home, "USERPROFILE=" + home,
		"XDG_CONFIG_HOME=" + home, "XDG_DATA_HOME=" + home, "APPDATA=" + home,
		"AGENT_TOOLS_STATE_DIR=" + filepath.Join(home, "tools-state"),
		"AGENT_MEMORY_DIR=" + filepath.Join(home, "memory-state"),
		"AGENT_MEMORY_NO_UPDATE=1", "AGENT_TOOLS_NO_UPDATE=1", "NO_COLOR=1",
	}
}

func TestPinnedBundledMCPReadsGoModuleOverRealStdio(t *testing.T) {
	directory := pinnedBundleContractDirectory(t)
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	root, err := filepath.Abs(filepath.Join(cwd, ".."))
	if err != nil {
		t.Fatal(err)
	}
	output := runPinnedBundledMCPStdio(t, directory, root, nil, strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"code_read","arguments":{"file":"go.mod","lines":"1:2"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"code_read","arguments":{}}}`,
		"",
	}, "\n"))
	lines := bytes.Split(bytes.TrimSpace(output), []byte("\n"))
	if len(lines) != 4 {
		t.Fatalf("expected four MCP responses, got %d: %s", len(lines), output)
	}
	var listed struct {
		Result struct {
			Tools []storage.TaskTool `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(lines[1], &listed); err != nil {
		t.Fatalf("pinned tool listing: %s err=%v", lines[1], err)
	}
	var actualNames, expectedNames []string
	for _, tool := range listed.Result.Tools {
		actualNames = append(actualNames, tool.Name)
	}
	for _, tool := range bundledToolCatalog {
		expectedNames = append(expectedNames, tool.Name)
	}
	for _, tool := range memoryExtraSpecs {
		expectedNames = append(expectedNames, tool.Name)
	}
	expectedNames = append(expectedNames, memoryForgetQueryTool.Name)
	for _, tool := range filesystemTools {
		expectedNames = append(expectedNames, tool.Name)
	}
	for _, tool := range textTools {
		expectedNames = append(expectedNames, tool.Name)
	}
	expectedNames = append(expectedNames, memoryOKFValidateTool.Name)
	expectedNames = append(expectedNames, findFilesTool.Name)
	expectedNames = append(expectedNames, knowledgeRefsTool.Name, memoryProjectsTool.Name)
	for _, tool := range indexedQueryTools {
		expectedNames = append(expectedNames, tool.Name)
	}
	slices.Sort(actualNames)
	slices.Sort(expectedNames)
	if !slices.Equal(actualNames, expectedNames) {
		t.Fatalf("listed tools = %v, want %v", actualNames, expectedNames)
	}
	var read, missing struct {
		Result storage.ToolResult `json:"result"`
	}
	if err := json.Unmarshal(lines[2], &read); err != nil || read.Result.IsError || len(read.Result.Content) != 1 || !strings.Contains(read.Result.Content[0].Text, "module github.com/nitecon/amux") {
		t.Fatalf("real code_read: %s err=%v", lines[2], err)
	}
	if err := json.Unmarshal(lines[3], &missing); err != nil || !missing.Result.IsError {
		t.Fatalf("missing argument did not return a tool error: %s err=%v", lines[3], err)
	}
}

func TestPinnedBundledMCPReturnsCodeReadOutputAboveFiveMiB(t *testing.T) {
	directory := pinnedBundleContractDirectory(t)
	workDirectory := t.TempDir()
	payload := strings.Repeat("x", (5<<20)+4096)
	path := filepath.Join(workDirectory, "large.txt")
	if err := os.WriteFile(path, []byte(payload), 0600); err != nil {
		t.Fatal(err)
	}
	call, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "tools/call",
		"params": map[string]any{"name": "code_read", "arguments": map[string]string{"file": path}},
	})
	if err != nil {
		t.Fatal(err)
	}
	output := runPinnedBundledMCPStdio(t, directory, workDirectory, nil,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		string(call),
		"",
	)
	lines := bytes.Split(bytes.TrimSpace(output), []byte("\n"))
	if len(lines) != 2 {
		t.Fatalf("pinned code_read responses=%d, want initialize and one tool response", len(lines))
	}
	if len(lines[1]) <= 5<<20 {
		t.Fatalf("pinned code_read response size=%d, want above 5 MiB", len(lines[1]))
	}
	var response struct {
		ID     json.RawMessage    `json:"id"`
		Result storage.ToolResult `json:"result"`
	}
	if err := json.Unmarshal(lines[1], &response); err != nil {
		t.Fatal(err)
	}
	if string(response.ID) != "2" || response.Result.IsError || len(response.Result.Content) != 1 {
		t.Fatalf("pinned code_read response id/error/content=%s/%v/%d", response.ID, response.Result.IsError, len(response.Result.Content))
	}
	if response.Result.Content[0].Text != payload {
		t.Fatalf("pinned code_read body length=%d, want %d", len(response.Result.Content[0].Text), len(payload))
	}
}

func runPinnedBundledMCPStdio(t *testing.T, directory, workDirectory string, extraEnvironment []string, requests ...string) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	home := t.TempDir()
	if err := config.SaveClient(filepath.Join(home, ".amux", "config.yaml"), config.Client{
		GatewayEndpoint: "https://gateway.example", APIKeyEnv: "GATEWAY_API_KEY",
	}); err != nil {
		t.Fatal(err)
	}
	command := exec.CommandContext(ctx, os.Args[0], "mcp", "--directory", workDirectory)
	command.Dir = home
	command.Env = append(pinnedBundleContractEnvironment(home), "AMUX_MCP_PROCESS_TEST=1", "AMUX_BUNDLED_DIR="+directory)
	command.Env = append(command.Env, extraEnvironment...)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	client := sdk.NewClient(&sdk.Implementation{Name: "amux-bundle-test", Version: "1"}, nil)
	session, err := client.Connect(ctx, &sdk.CommandTransport{Command: command}, nil)
	if err != nil {
		t.Fatalf("connect to bundled stdio process: %v stderr=%s", err, stderr.String())
	}
	defer session.Close()
	var output bytes.Buffer
	encoder := json.NewEncoder(&output)
	for line := range strings.SplitSeq(strings.Join(requests, "\n"), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var request struct {
			ID     json.RawMessage
			Method string
			Params struct {
				Name      string
				Arguments json.RawMessage
			}
		}
		if err := json.Unmarshal([]byte(line), &request); err != nil {
			t.Fatal(err)
		}
		var result any
		switch request.Method {
		case "initialize":
			result = session.InitializeResult()
		case "notifications/initialized":
			continue
		case "tools/list":
			result, err = session.ListTools(ctx, nil)
		case "tools/call":
			result, err = session.CallTool(ctx, &sdk.CallToolParams{Name: request.Params.Name, Arguments: request.Params.Arguments})
		default:
			t.Fatalf("unexpected fixture method %q", request.Method)
		}
		if err != nil {
			t.Fatalf("bundled stdio request %s: %v", request.Method, err)
		}
		if err := encoder.Encode(struct {
			ID     json.RawMessage `json:"id"`
			Result any             `json:"result"`
		}{request.ID, result}); err != nil {
			t.Fatal(err)
		}
	}
	return output.Bytes()
}

func TestPinnedBundledMemoryUpdateRetainsTombstone(t *testing.T) {
	directory := pinnedBundleContractDirectory(t)
	root, conn, memoryDirectory := isolatedPinnedMemoryContract(t, directory)
	defer conn.Close()
	id := "aaaaaaaa-0000-1111-2222-000000000901"
	insertPinnedTombstone(t, conn, id, "amux")

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, filepath.Join(directory, bundledToolFileName("memory")), "update", "--content=replacement lesson", "--tags=transactions", "--", id)
	command.Dir = root
	command.Env = append(pinnedBundleContractEnvironment(t.TempDir()), "AGENT_MEMORY_DIR="+memoryDirectory, "AGENT_MEMORY_GATEWAY_AUTO_SYNC=false")
	output, err := command.CombinedOutput()
	if err == nil {
		t.Fatalf("pinned update unexpectedly succeeded: %s", output)
	}
	text := string(output)
	if !strings.Contains(text, "tombstoned gateway identity") || !strings.Contains(text, "memory copy --id") || strings.Contains(text, `status="updated"`) {
		t.Fatalf("memory_update recovery response=%q", text)
	}
	assertPinnedTombstoneRetained(t, conn, id)
}

func TestPinnedBundledMemoryPushAllContinuesPastTombstones(t *testing.T) {
	directory := pinnedBundleContractDirectory(t)
	root, conn, memoryDirectory := isolatedPinnedMemoryContract(t, directory)
	defer conn.Close()
	insertPinnedTombstone(t, conn, "aaaaaaaa-0000-1111-2222-000000000901", "a-project")
	insertPinnedTombstone(t, conn, "aaaaaaaa-0000-1111-2222-000000000902", "z-project")

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, filepath.Join(directory, bundledToolFileName("memory")), "push", "--all")
	command.Dir = root
	command.Env = append(pinnedBundleContractEnvironment(t.TempDir()),
		"AGENT_MEMORY_DIR="+memoryDirectory,
		"AGENT_MEMORY_GATEWAY_AUTO_SYNC=false",
		"AGENT_MEMORY_GATEWAY_URL=http://127.0.0.1:9",
		"AGENT_MEMORY_GATEWAY_API_KEY=isolated-test-key",
		"AMUX_BUNDLED_DIR="+directory,
	)
	output, err := command.CombinedOutput()
	text := string(output)
	if err != nil {
		t.Fatalf("pinned memory push --all: %v: %s", err, text)
	}
	for _, want := range []string{"push_all_complete", `projects="2"`, `blocked="2"`, `rejected="0"`} {
		if !strings.Contains(text, want) {
			t.Errorf("push --all output omits %q: %s", want, text)
		}
	}
	if strings.Contains(text, "memory copy --id") {
		t.Errorf("push --all requested tombstone recovery: %s", text)
	}
	var retained int
	if err := conn.QueryRow("SELECT COUNT(*) FROM memory_gateway_sync WHERE tombstone_deleted = 1").Scan(&retained); err != nil {
		t.Fatal(err)
	}
	if retained != 2 {
		t.Fatalf("retained tombstones=%d, want 2", retained)
	}
}

func isolatedPinnedMemoryContract(t *testing.T, directory string) (string, *sql.DB, string) {
	t.Helper()
	root := t.TempDir()
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(home, 0700); err != nil {
		t.Fatal(err)
	}
	memoryDirectory := filepath.Join(root, "memory")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, filepath.Join(directory, bundledToolFileName("memory")), "list", "--limit", "1")
	command.Dir = root
	command.Env = append(pinnedBundleContractEnvironment(home),
		"AGENT_MEMORY_DIR="+memoryDirectory,
		"AGENT_MEMORY_GATEWAY_AUTO_SYNC=false",
		"AMUX_BUNDLED_DIR="+directory,
	)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("initialize isolated pinned memory database: %v: %s", err, output)
	}
	db, err := sql.Open("sqlite", filepath.Join(memoryDirectory, "memory.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Ping(); err != nil {
		db.Close()
		t.Fatal(err)
	}
	return root, db, memoryDirectory
}

func insertPinnedTombstone(t *testing.T, db *sql.DB, id, project string) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO memories (id, content, content_raw, tags, project,
		created_at, updated_at, memory_type)
		VALUES (?, 'retained lesson', 'original lesson', '["undo"]', ?,
		'2026-01-01', '2026-01-01', 'project')`, id, project)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`INSERT INTO memory_gateway_sync (local_memory_id, project,
		gateway_memory_id, last_seen_server_revision, sync_state,
		tombstone_deleted, created_at, updated_at)
		VALUES (?, ?, ?, 10, 'tombstone', 1, '2026-01-01', '2026-01-01')`, id, project, id)
	if err != nil {
		t.Fatal(err)
	}
}

func assertPinnedTombstoneRetained(t *testing.T, db *sql.DB, id string) {
	t.Helper()
	var content, raw, tags, updated string
	var tombstone bool
	err := db.QueryRow(`SELECT m.content, m.content_raw, m.tags, m.updated_at,
		s.tombstone_deleted FROM memories m JOIN memory_gateway_sync s
		ON s.local_memory_id = m.id WHERE m.id = ?`, id).
		Scan(&content, &raw, &tags, &updated, &tombstone)
	if err != nil {
		t.Fatal(err)
	}
	if content != "retained lesson" || raw != "original lesson" || tags != `["undo"]` || updated != "2026-01-01" || !tombstone {
		t.Fatalf("retained row=(%q, %q, %q, %q, %v)", content, raw, tags, updated, tombstone)
	}
}
