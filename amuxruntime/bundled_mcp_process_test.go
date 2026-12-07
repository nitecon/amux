package amuxruntime

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/nitecon/amux/config"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nitecon/amux/bundledtools"
	"github.com/nitecon/amux/gateway"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/testfixture"
)

func TestStandaloneMCPListsAndRunsOnlyAvailableBundledTools(t *testing.T) {
	writeMCPTestSettings(t, config.Client{GatewayEndpoint: "https://gateway.example"})
	binDirectory := t.TempDir()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	testfixture.CopyExecutable(t, executable, filepath.Join(binDirectory, bundledtools.FileName("memory")))
	testfixture.CopyExecutable(t, executable, filepath.Join(binDirectory, bundledtools.FileName("agent-tools")))
	workDirectory := t.TempDir()
	marker := filepath.Join(t.TempDir(), "child.json")
	t.Setenv("AMUX_BUNDLED_DIR", binDirectory)
	t.Setenv("AMUX_AGENT_PROJECT", workDirectory)
	t.Setenv("AMUX_BUNDLED_RUNNER_FIXTURE", "1")
	t.Setenv("AMUX_BUNDLED_RUNNER_FIXTURE_MARKER", marker)
	t.Setenv("AMUX_BUNDLED_RUNNER_FIXTURE_STDOUT", "fixture output")
	t.Setenv("AMUX_BUNDLED_RUNNER_FIXTURE_STDERR", "")
	t.Setenv("AMUX_BUNDLED_RUNNER_FIXTURE_EXIT", "0")
	t.Setenv("AMUX_BUNDLED_RUNNER_FIXTURE_WAIT", "")
	t.Setenv("AMUX_BUNDLED_RUNNER_FIXTURE_KEEP", "inherited")
	t.Setenv("AGENT_MEMORY_NO_UPDATE", "0")
	t.Setenv("AGENT_TOOLS_NO_UPDATE", "0")

	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"memory_search","arguments":{"query":"-literal $(touch should-not-exist) Î»"}}}`,
		"",
	}, "\n")
	var output, stderr bytes.Buffer
	if err := runMCP(t, context.Background(), nil, io.NopCloser(strings.NewReader(input)), &output, &stderr, os.Getenv); err != nil {
		t.Fatalf("standalone MCP: %v; stderr=%s", err, stderr.String())
	}
	lines := strings.Split(strings.TrimSuffix(output.String(), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("MCP responses=%d, want initialize/list/call: %s", len(lines), output.String())
	}
	var listed struct {
		Result struct {
			Tools []storage.TaskTool `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[1]), &listed); err != nil {
		t.Fatal(err)
	}
	wantTools := map[string]bool{
		"code_read": true, "code_search": true, "code_symbol": true, "code_symbols": true,
		"doc_outline": true, "doc_section": true, "file_ops": true, "find_files": true, "grep": true,
		"knowledge_get": true, "knowledge_graph": true, "list": true, "memory_get": true,
		"memory_search": true, "memory_store": true, "memory_update": true, "memory_okf_validate": true, "okf_validate": true,
		"project_summary": true, "sed": true, "tree": true,
	}
	for _, tool := range listed.Result.Tools {
		if !wantTools[tool.Name] {
			t.Fatalf("unexpected or duplicate standalone tool %q", tool.Name)
		}
		delete(wantTools, tool.Name)
	}
	if len(wantTools) != 0 {
		t.Fatalf("standalone catalog missing tools: %v", wantTools)
	}
	var called struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[2]), &called); err != nil || len(called.Result.Content) != 1 || called.Result.Content[0].Text != "fixture output" {
		t.Fatalf("bundled call result=%+v err=%v line=%s", called, err, lines[2])
	}
	record := readBundledRunnerFixtureRecord(t, marker)
	canonicalWorkDirectory, err := filepath.EvalSymlinks(workDirectory)
	if err != nil {
		t.Fatal(err)
	}
	wantArgs := []string{"search", "--", "-literal $(touch should-not-exist) Î»"}
	if !reflect.DeepEqual(record.Args, wantArgs) || !testfixture.SameDirectory(record.Directory, canonicalWorkDirectory) || record.MemoryNoUpdate != "1" || record.ToolsNoUpdate != "1" || record.Inherited != "inherited" || !record.StdinEOF {
		t.Fatalf("bundled child record=%+v, want args=%q cwd=%q with inherited env and EOF stdin", record, wantArgs, canonicalWorkDirectory)
	}
	if _, err := os.Stat(filepath.Join(workDirectory, "should-not-exist")); !os.IsNotExist(err) {
		t.Fatalf("literal argument was executed as shell: stat error=%v", err)
	}
}

func TestNativeMCPUsesGatewaySearchWithoutLaunchingAvailableHelper(t *testing.T) {
	binDirectory := t.TempDir()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	testfixture.CopyExecutable(t, executable, filepath.Join(binDirectory, bundledtools.FileName("agent-tools")))
	workDirectory := t.TempDir()
	if err := os.WriteFile(filepath.Join(workDirectory, "selected.go"), []byte("package fixture\nfunc NativeFixture() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	knowledge := filepath.Join(workDirectory, ".agents", "knowledge")
	if err := os.MkdirAll(knowledge, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(knowledge, "guide.md"), []byte("---\ntype: Guide\ntitle: Selected guide\n---\n# Selected guide\nneedle shared\n"), 0600); err != nil {
		t.Fatal(err)
	}
	decoy := t.TempDir()
	if err := os.WriteFile(filepath.Join(decoy, "selected.go"), []byte("package fixture\nfunc ForeignFixture() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "native-child.json")
	store, err := storage.Open(t.Context(), filepath.Join(t.TempDir(), "gateway.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.InsertProject(t.Context(), storage.Project{Ident: "native-project", ChannelName: "native-project", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	handler, err := gateway.NewHandler(store, "fixture-key")
	if err != nil {
		t.Fatal(err)
	}
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	var gatewayRequests atomic.Int32
	var unauthorizedRequests atomic.Int32
	trap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gatewayRequests.Add(1)
		if r.Header.Get("Authorization") != "Bearer fixture-key" {
			unauthorizedRequests.Add(1)
		}
		handler.ServeHTTP(w, r)
	}))
	defer trap.Close()
	t.Setenv("AMUX_MCP_PROCESS_TEST", "1")
	t.Setenv("AMUX_BUNDLED_DIR", binDirectory)
	t.Setenv("AMUX_AGENT_PROJECT", decoy) // explicit saved directory must take precedence
	t.Setenv("AMUX_BUNDLED_RUNNER_FIXTURE", "1")
	t.Setenv("AMUX_BUNDLED_RUNNER_FIXTURE_MARKER", marker)
	t.Setenv("AMUX_BUNDLED_RUNNER_FIXTURE_STDOUT", "native local fixture")
	t.Setenv("AMUX_BUNDLED_RUNNER_FIXTURE_STDERR", "")
	t.Setenv("AMUX_BUNDLED_RUNNER_FIXTURE_EXIT", "0")
	t.Setenv("AMUX_BUNDLED_RUNNER_FIXTURE_WAIT", "")
	t.Setenv("GATEWAY_API_KEY", "fixture-key")

	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"code_read","arguments":{"file":"selected.go"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"code_search","arguments":{"query":"needle AND shared","type":"knowledge"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"code_search","arguments":{"query":"NativeFixture","type":"all"}}}`,
		"",
	}, "\n")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	writeMCPTestSettings(t, config.Client{GatewayEndpoint: trap.URL})
	command := exec.CommandContext(ctx, executable, "mcp", "--project", "native-project",
		"--conversation", "018f0000-0000-7000-8000-000000000001", "--session", "018f0000-0000-7000-8000-000000000002",
		"--instance", "018f0000-0000-7000-8000-000000000003", "--provider", "codex", "--os", "linux", "--directory", workDirectory)
	command.Env = os.Environ()
	command.Stdin = strings.NewReader(input)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	output, err := command.Output()
	if err != nil {
		t.Fatalf("native MCP process: %v stderr=%s", err, stderr.String())
	}
	lines := strings.Split(strings.TrimSuffix(string(output), "\n"), "\n")
	if len(lines) != 5 {
		t.Fatalf("MCP responses=%d, want initialize/list/three calls: %s", len(lines), output)
	}
	responses := map[int][]byte{}
	for _, line := range lines {
		var envelope struct {
			ID int `json:"id"`
		}
		if err := json.Unmarshal([]byte(line), &envelope); err != nil {
			t.Fatal(err)
		}
		if _, exists := responses[envelope.ID]; exists {
			t.Fatalf("duplicate response ID %d", envelope.ID)
		}
		responses[envelope.ID] = []byte(line)
	}
	var listed struct {
		Result struct {
			Tools []storage.TaskTool `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(responses[2], &listed); err != nil {
		t.Fatal(err)
	}
	toolNames := make(map[string]bool, len(listed.Result.Tools))
	for _, tool := range listed.Result.Tools {
		toolNames[tool.Name] = true
	}
	if !toolNames["task_list"] || !toolNames["submit_work"] || !toolNames["code_read"] || !toolNames["code_symbol"] {
		t.Fatalf("native catalog lost task, submission, or bundled tools: %v", toolNames)
	}
	type callResponse struct {
		ID     int `json:"id"`
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	results := map[int]callResponse{}
	for _, id := range []int{3, 4, 5} {
		var called callResponse
		if err := json.Unmarshal(responses[id], &called); err != nil {
			t.Fatal(err)
		}
		results[id] = called
	}
	for id, want := range map[int]string{3: "func NativeFixture", 4: "guide.md", 5: "NativeFixture"} {
		called, ok := results[id]
		if !ok || called.Result.IsError || len(called.Result.Content) != 1 || !strings.Contains(called.Result.Content[0].Text, want) || strings.Contains(called.Result.Content[0].Text, "ForeignFixture") {
			t.Fatalf("native response %d=%+v", id, called)
		}
	}
	if gatewayRequests.Load() == 0 || unauthorizedRequests.Load() != 0 {
		t.Fatalf("gateway requests=%d unauthorized=%d", gatewayRequests.Load(), unauthorizedRequests.Load())
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("available helper unexpectedly launched: %v", err)
	}
}

func TestManagedMCPInitializeSkipsRecallAndKeepsCapabilityHints(t *testing.T) {
	binDirectory := t.TempDir()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	testfixture.CopyExecutable(t, executable, filepath.Join(binDirectory, bundledtools.FileName("memory")))
	workDirectory := t.TempDir()
	if err := os.Mkdir(filepath.Join(workDirectory, ".claude"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDirectory, ".claude", "settings.json"), []byte(`{"hooks":["memory hook --agent claude"]}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(workDirectory, ".claude"))
	marker := filepath.Join(t.TempDir(), "startup-memory.json")
	t.Setenv("AMUX_MCP_PROCESS_TEST", "1")
	t.Setenv("AMUX_BUNDLED_DIR", binDirectory)
	t.Setenv("AMUX_BUNDLED_RUNNER_FIXTURE", "1")
	t.Setenv("AMUX_BUNDLED_RUNNER_FIXTURE_MARKER", marker)
	const recalled = "durable memory fixture\none\n two\r\nthree"
	t.Setenv("AMUX_BUNDLED_RUNNER_FIXTURE_STDOUT", recalled)
	t.Setenv("AMUX_BUNDLED_RUNNER_FIXTURE_STDERR", "")
	t.Setenv("AMUX_BUNDLED_RUNNER_FIXTURE_EXIT", "0")
	t.Setenv("AMUX_BUNDLED_RUNNER_FIXTURE_WAIT", "")
	t.Setenv("GATEWAY_API_KEY", "fixture-key")
	if err := os.Unsetenv("AMUX_DESKTOP_GUIDANCE"); err != nil {
		t.Fatal(err)
	}
	requests := make(chan struct {
		method, path, authorization string
		body                        json.RawMessage
	}, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		requests <- struct {
			method, path, authorization string
			body                        json.RawMessage
		}{r.Method, r.URL.Path, r.Header.Get("Authorization"), body}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"project_ident":"native-project","model_identity":"fixture","results":[{"memory":{"project_ident":"native-project","content":"durable memory fixture\none\n two\r\nthree"},"score":1}]}`)
	}))
	defer server.Close()
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`,
		"",
	}, "\n")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	writeMCPTestSettings(t, config.Client{GatewayEndpoint: server.URL})
	command := exec.CommandContext(ctx, executable, "mcp", "--project", "native-project",
		"--conversation", "018f0000-0000-7000-8000-000000000001", "--session", "018f0000-0000-7000-8000-000000000002",
		"--instance", "018f0000-0000-7000-8000-000000000003", "--provider", "claude", "--os", "linux", "--directory", workDirectory)
	command.Env = os.Environ()
	command.Stdin = strings.NewReader(input)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	output, err := command.Output()
	if err != nil {
		t.Fatalf("native MCP initialize: %v stderr=%s", err, stderr.String())
	}
	lines := strings.Split(strings.TrimSuffix(string(output), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("MCP responses=%d, want initialize/list: %s", len(lines), output)
	}
	var initialized struct {
		Result struct {
			Instructions string `json:"instructions"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[0]), &initialized); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"[Amux session guidance]", "code_symbols", "memory_search and memory_get MCP tools", "memory_update"} {
		if !strings.Contains(initialized.Result.Instructions, want) {
			t.Fatalf("initialize instructions missing %q: %q", want, initialized.Result.Instructions)
		}
	}
	if strings.Contains(initialized.Result.Instructions, recalled) {
		t.Fatal("managed startup duplicated per-turn recall")
	}
	if !strings.Contains(initialized.Result.Instructions, "code_search") || !strings.Contains(lines[1], `"name":"code_search"`) {
		t.Fatalf("gateway-bound install should expose and advertise native search: instructions=%q tools=%s", initialized.Result.Instructions, lines[1])
	}
	if !strings.Contains(lines[1], `"name":"code_symbols"`) {
		t.Fatal("memory-only install omitted native file symbols")
	}
	if strings.Contains(initialized.Result.Instructions, "WorkingContext") {
		t.Fatal("startup guidance advertised shared handoff context")
	}
	if !strings.Contains(lines[1], `"name":"memory_search"`) || !strings.Contains(lines[1], `"name":"memory_update"`) {
		t.Fatalf("memory-only install omitted memory tools: %s", lines[1])
	}
	select {
	case request := <-requests:
		t.Fatalf("managed startup queried memory: %+v", request)
	default:
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("memory helper unexpectedly ran: %v", err)
	}
	for _, tc := range []struct{ name, provider, desktop string }{
		{"codex provider precedence", "codex", ""},
		{"desktop guidance precedence", "claude", "desktop supplied"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			if tc.desktop != "" {
				t.Setenv("AMUX_DESKTOP_GUIDANCE", tc.desktop)
			}
			command := exec.CommandContext(ctx, executable, "mcp", "--project", "native-project",
				"--conversation", "018f0000-0000-7000-8000-000000000001", "--session", "018f0000-0000-7000-8000-000000000002",
				"--instance", "018f0000-0000-7000-8000-000000000003", "--provider", tc.provider, "--os", "linux", "--directory", workDirectory)
			command.Env = os.Environ()
			command.Stdin = strings.NewReader(input)
			output, err := command.Output()
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(strings.TrimSuffix(string(output), "\n"), "\n")
			if len(lines) != 2 {
				t.Fatalf("unexpected MCP responses: %s", output)
			}
			var response struct {
				Result struct {
					Instructions string `json:"instructions"`
				} `json:"result"`
			}
			if err := json.Unmarshal([]byte(lines[0]), &response); err != nil {
				t.Fatal(err)
			}
			if response.Result.Instructions != "" {
				t.Fatalf("unexpected startup instructions: %q", response.Result.Instructions)
			}
			select {
			case request := <-requests:
				t.Fatalf("suppressed guidance queried memory: %+v", request)
			default:
			}
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Fatalf("memory helper unexpectedly ran: %v", err)
			}
		})
	}
	t.Run("native search without helper", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		t.Setenv("AMUX_BUNDLED_DIR", t.TempDir())
		command := exec.CommandContext(ctx, executable, "mcp", "--project", "native-project",
			"--conversation", "018f0000-0000-7000-8000-000000000001", "--session", "018f0000-0000-7000-8000-000000000002",
			"--instance", "018f0000-0000-7000-8000-000000000003", "--provider", "claude", "--os", "linux", "--directory", workDirectory)
		command.Env = os.Environ()
		command.Stdin = strings.NewReader(input)
		output, err := command.Output()
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSuffix(string(output), "\n"), "\n")
		if len(lines) != 2 || !strings.Contains(lines[1], `"name":"memory_search"`) {
			t.Fatalf("missing native search: %s", output)
		}
		select {
		case request := <-requests:
			t.Fatalf("helper-free managed startup queried memory: %+v", request)
		default:
		}
	})
}

func TestMCPRejectsPartialNativeConfigurationAndInvalidExplicitDirectory(t *testing.T) {
	for _, args := range [][]string{{"--project", "demo"}, {"--goal", "release"}} {
		var output bytes.Buffer
		err := runMCP(t, context.Background(), args, io.NopCloser(strings.NewReader("")), &output, &bytes.Buffer{}, func(string) string { return "" })
		if err == nil || !strings.Contains(err.Error(), "native MCP requires") || output.Len() != 0 {
			t.Errorf("runMCP(%q) = %v output=%s, want partial native config error before serving", args, err, output.String())
		}
	}
	t.Setenv("AMUX_AGENT_PROJECT", t.TempDir())
	missing := filepath.Join(t.TempDir(), "missing-checkout")
	var output bytes.Buffer
	err := runMCP(t, context.Background(), []string{"--directory", missing}, io.NopCloser(strings.NewReader("")), &output, &bytes.Buffer{}, os.Getenv)
	if err == nil || !strings.Contains(err.Error(), "existing directory") || output.Len() != 0 {
		t.Fatalf("invalid explicit directory = %v output=%s, want early error despite valid environment fallback", err, output.String())
	}
}
