package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nitecon/amux/config"
	client "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/worker"
	"github.com/nitecon/amux/worker/identity/agent"
)

func TestNativeMemorySearchWithoutHelperUsesBoundGateway(t *testing.T) {
	t.Setenv("AMUX_BUNDLED_DIR", t.TempDir())
	calls := 0
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != http.MethodPost || r.URL.Path != "/v1/projects/stable-project/memories/search" || r.Header.Get("Authorization") != "Bearer test-key" {
			t.Errorf("unexpected gateway request %s %s", r.Method, r.URL.Path)
		}
		var request memory.RetrievalRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Query != "conventions" || request.Limit != 3 {
			t.Errorf("retrieval request=%+v err=%v", request, err)
		}
		_, _ = w.Write([]byte(`{"project_ident":"stable-project","model_identity":"test-model","results":[{"memory":{"id":"prior-id","project_ident":"another-project","content":"prior-art lesson"},"score":0.5}]}`))
	}))
	defer host.Close()
	api, err := client.New(host.URL, "test-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	catalog := mcpTools(t.Context(), api, worker.HandoffBinding{Project: "stable-project", Directory: directory, Owner: agent.Origin{Provider: "codex"}}, directory, "", nil, false)
	found := false
	for _, tool := range catalog.tools {
		found = found || tool.Name == "memory_search"
	}
	if !found {
		t.Fatal("native memory_search missing without helpers")
	}
	result, err := catalog.call(t.Context(), "memory_search", json.RawMessage(`{"query":"conventions","limit":"3"}`))
	if err != nil || result.IsError || len(result.Content) != 1 || !strings.Contains(result.Content[0].Text, "prior-art lesson") || !strings.Contains(result.Content[0].Text, "another-project") {
		t.Fatalf("native search=%+v err=%v", result, err)
	}
	for _, args := range []string{`{"query":"conventions","limit":"bad"}`, `{"query":"conventions","limit":"101"}`, `{}`} {
		result, err := catalog.call(t.Context(), "memory_search", json.RawMessage(args))
		if err != nil || !result.IsError {
			t.Fatalf("bad arguments %s: %+v %v", args, result, err)
		}
	}
	if calls != 1 {
		t.Fatalf("gateway calls=%d, want exactly one valid search", calls)
	}
}

func TestNativeRetrievalOptionsReachPrivateGatewayThroughSDK(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	var requests []memory.RetrievalRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer code-symbol-test-secret" {
			t.Errorf("gateway request method=%s auth=%q", r.Method, r.Header.Get("Authorization"))
		}
		var request memory.RetrievalRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode retrieval request: %v", err)
		}
		mu.Lock()
		paths = append(paths, r.URL.Path)
		requests = append(requests, request)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"project_ident":"demo","model_identity":"fixture","results":[{"memory":{"id":"result","project_ident":"demo","content":"fixture result"},"score":0.5,"graph_relation":"supports","graph_distance":2}]}`))
	}))
	defer server.Close()
	home := t.TempDir()
	if err := config.SaveClient(filepath.Join(home, ".amux", "config.yaml"), config.Client{GatewayEndpoint: server.URL, APIKeyEnv: "AMUX_CODE_SYMBOL_TEST_KEY"}); err != nil {
		t.Fatal(err)
	}
	session, ctx := connectCodeSymbolMCP(t, home, t.TempDir(), t.TempDir(), true)
	defer session.Close()
	listed, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	definitions := map[string]json.RawMessage{}
	for _, tool := range listed.Tools {
		if tool.Name == "memory_search" || tool.Name == "memory_context" {
			encoded, marshalErr := json.Marshal(tool.InputSchema)
			if marshalErr != nil {
				t.Fatal(marshalErr)
			}
			definitions[tool.Name] = encoded
		}
	}
	if len(definitions) != 2 {
		t.Fatalf("missing native retrieval tools: %v", definitions)
	}
	call := func(name string, args map[string]any) *sdk.CallToolResult {
		t.Helper()
		result, callErr := session.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: args})
		if callErr != nil {
			t.Fatalf("call %s: %v", name, callErr)
		}
		return result
	}
	search := call("memory_search", map[string]any{
		"query": "search query", "scope": "global", "limit": 4,
		"only": "demo", "no_project_boost": true, "graph_depth": 0,
		"concept_type": "decision", "tag": "approved",
	})
	if search.IsError || len(search.Content) != 1 || !strings.Contains(search.Content[0].(*sdk.TextContent).Text, "fixture result") {
		t.Fatalf("memory_search result=%+v", search)
	}
	contextResult := call("memory_context", map[string]any{
		"description": "task context", "scope": "global", "only": "__global__", "limit": 0,
		"no_project_boost": "false", "graph_depth": "2", "concept_type": "reference", "tag": "useful",
	})
	if contextResult.IsError || len(contextResult.Content) != 1 || !strings.Contains(contextResult.Content[0].(*sdk.TextContent).Text, "[neighbor=supports@2]") || !strings.Contains(contextResult.Content[0].(*sdk.TextContent).Text, "fixture result") {
		t.Fatalf("memory_context result=%+v", contextResult)
	}
	defaultSearch := call("memory_search", map[string]any{"query": "default search"})
	if defaultSearch.IsError {
		t.Fatalf("default search=%+v", defaultSearch)
	}
	mu.Lock()
	gotPaths := append([]string(nil), paths...)
	gotRequests := append([]memory.RetrievalRequest(nil), requests...)
	mu.Unlock()
	wantPaths := []string{"/v1/projects/__global__/memories/search", "/v1/projects/__global__/memories/search", "/v1/projects/demo/memories/search"}
	if strings.Join(gotPaths, "|") != strings.Join(wantPaths, "|") {
		t.Fatalf("gateway routes=%v want=%v", gotPaths, wantPaths)
	}
	if gotRequests[0].Query != "search query" || gotRequests[0].Limit != 4 || gotRequests[0].OnlyProject != "demo" || !gotRequests[0].NoProjectBoost || gotRequests[0].GraphDepth == nil || *gotRequests[0].GraphDepth != 0 || gotRequests[0].ConceptType != "decision" || gotRequests[0].Tag != "approved" {
		t.Fatalf("search mapping=%+v", gotRequests[0])
	}
	if gotRequests[1].Query != "task context" || gotRequests[1].Limit != 5 || gotRequests[1].OnlyProject != "__global__" || gotRequests[1].NoProjectBoost || gotRequests[1].GraphDepth == nil || *gotRequests[1].GraphDepth != 2 || gotRequests[1].ConceptType != "reference" || gotRequests[1].Tag != "useful" {
		t.Fatalf("context mapping=%+v", gotRequests[1])
	}
	if gotRequests[2].Query != "default search" || gotRequests[2].Limit != 10 || gotRequests[2].GraphDepth != nil {
		t.Fatalf("default search mapping=%+v", gotRequests[2])
	}
	invalid := call("memory_search", map[string]any{"query": "invalid", "graph_depth": -1})
	if !invalid.IsError {
		t.Fatal("negative graph depth was accepted")
	}
	invalid = call("memory_context", map[string]any{"description": "invalid", "no_project_boost": "sometimes"})
	if !invalid.IsError {
		t.Fatal("invalid no_project_boost was accepted")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := session.CallTool(canceled, &sdk.CallToolParams{Name: "memory_search", Arguments: map[string]any{"query": "canceled"}}); err == nil {
		t.Fatal("canceled MCP search unexpectedly succeeded")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(requests) != 3 {
		t.Fatalf("invalid options reached the gateway: %d requests", len(requests))
	}
	if len(definitions) != 2 {
		t.Fatalf("tool schemas missing: %v", definitions)
	}
}
