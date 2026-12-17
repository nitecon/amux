package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	client "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker"
	"github.com/nitecon/amux/worker/identity/agent"
)

func TestNativeMemoryCRUDUsesOneGatewayAcrossScopes(t *testing.T) {
	ctx := t.Context()
	store, err := openMCPFixture(ctx, filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for _, project := range []string{"demo", "prior", "collision-a", "collision-b"} {
		if err := store.InsertProject(ctx, storage.Project{Ident: project, ChannelName: project, Kind: "adhoc"}); err != nil {
			t.Fatal(err)
		}
	}
	handler, err := gateway.NewHandler(store, "code-symbol-test-secret")
	if err != nil {
		t.Fatal(err)
	}
	var conflictOnPush atomic.Bool
	var api *client.Client
	var boundID string
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/projects/demo/memories/push" && conflictOnPush.CompareAndSwap(true, false) {
			content := "competing update"
			if _, err := memory.UpdateCurrent(t.Context(), api, "demo", boundID, &content, nil, nil); err != nil {
				t.Errorf("inject concurrent update: %v", err)
			}
		}
		handler.ServeHTTP(w, r)
	}))
	defer host.Close()
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	home := t.TempDir()
	if err := config.SaveClient(filepath.Join(home, ".amux", "config.yaml"), config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_CODE_SYMBOL_TEST_KEY"}); err != nil {
		t.Fatal(err)
	}
	session, sessionCtx := connectCodeSymbolMCP(t, home, t.TempDir(), t.TempDir(), true)
	defer session.Close()
	listed, err := session.ListTools(sessionCtx, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"memory_search": false, "memory_get": false, "memory_store": false, "memory_update": false}
	for _, tool := range listed.Tools {
		if _, ok := want[tool.Name]; ok {
			want[tool.Name] = true
		}
	}
	for name, found := range want {
		if !found {
			t.Fatalf("missing helper-free tool %s", name)
		}
	}
	call := func(name string, args any, expectError bool) string {
		t.Helper()
		result, err := session.CallTool(sessionCtx, &sdk.CallToolParams{Name: name, Arguments: args})
		if err != nil || result.IsError != expectError {
			t.Fatalf("%s result=%+v err=%v", name, result, err)
		}
		return codeSymbolText(t, result)
	}
	created := call("memory_store", map[string]any{"content": "bound lesson", "tags": "one, two", "agent": "", "source_file": "../missing.md"}, false)
	var receipt memory.PushResult
	if err := json.Unmarshal([]byte(created), &receipt); err != nil || receipt.GatewayMemoryID == nil {
		t.Fatalf("store=%s err=%v", created, err)
	}
	id := *receipt.GatewayMemoryID
	boundID = id
	api, err = client.New(host.URL, "code-symbol-test-secret", nil)
	if err != nil {
		t.Fatal(err)
	}
	globalOutput := call("memory_store", map[string]any{"content": "global lesson", "scope": "global"}, false)
	var global memory.PushResult
	if err := json.Unmarshal([]byte(globalOutput), &global); err != nil || global.GatewayMemoryID == nil {
		t.Fatalf("global=%s err=%v", globalOutput, err)
	}
	// A store that names no agent records the session's provider; an explicit
	// agent, even an empty one, is kept.
	if recalled := call("memory_recall", map[string]any{"scope": "global", "agent": "codex"}, false); !strings.Contains(recalled, *global.GatewayMemoryID) {
		t.Fatalf("recall by default agent=%s", recalled)
	}
	if recalled := call("memory_recall", map[string]any{"agent": "codex"}, false); strings.Contains(recalled, id) {
		t.Fatalf("explicit agent was replaced: %s", recalled)
	}
	if recalled := call("memory_recall", map[string]any{"agent": "aaaaaaaa-0000-4000-8000-000000000002"}, false); !strings.Contains(recalled, id) {
		t.Fatalf("bound session was not recorded as the source agent: %s", recalled)
	}
	if recalled := call("memory_recall", map[string]any{"agent": "user"}, false); strings.Contains(recalled, id) {
		t.Fatalf("bound session write was attributed to the human caller: %s", recalled)
	}
	prior, err := memory.StoreCurrent(ctx, api, "prior", memory.StoreRequest{Content: "prior lesson", MemoryType: "user"})
	if err != nil || prior.GatewayMemoryID == nil {
		t.Fatalf("prior=%+v err=%v", prior, err)
	}
	got := call("memory_get", map[string]any{"ids": id + " " + id[:8] + " " + *global.GatewayMemoryID + " " + *prior.GatewayMemoryID + " ffffffff"}, true)
	var results []memory.LookupResult
	if err := json.Unmarshal([]byte(got), &results); err != nil || len(results) != 5 || results[0].Memory == nil || results[1].Memory == nil || results[2].Memory == nil || results[3].Memory == nil || results[4].Error == "" {
		t.Fatalf("get=%s err=%v", got, err)
	}
	if results[2].Memory.ProjectIdent != memory.GlobalScopeIdent || results[2].Memory.MemoryType != "user" || results[3].Memory.ProjectIdent != "prior" {
		t.Fatalf("wrong scopes: %s", got)
	}
	var provenance struct {
		Current struct {
			Snapshot string `json:"snapshot_json"`
		} `json:"_amux_memory_current"`
	}
	storedRecord, err := memory.CurrentRecord(ctx, api, "demo", id)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(storedRecord.Provenance)
	if err != nil || json.Unmarshal(raw, &provenance) != nil {
		t.Fatalf("provenance=%s err=%v", raw, err)
	}
	var snapshot struct {
		Agent      *string `json:"agent"`
		SourceFile *string `json:"source_file"`
	}
	if err := json.Unmarshal([]byte(provenance.Current.Snapshot), &snapshot); err != nil || snapshot.Agent == nil || *snapshot.Agent != "" || snapshot.SourceFile == nil || *snapshot.SourceFile != "../missing.md" || storedRecord.SourceAgentID == nil || *storedRecord.SourceAgentID != "aaaaaaaa-0000-4000-8000-000000000002" {
		t.Fatalf("snapshot=%+v err=%v", snapshot, err)
	}
	checkAccess := func(want int64) {
		t.Helper()
		err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
			access, found, err := tx.MemoryAccess(ctx, "demo", id)
			if err == nil && (!found || access.Count != want) {
				t.Errorf("access count=%+v found=%v want=%d", access, found, want)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	checkAccess(1)
	updated := call("memory_update", map[string]any{"id": id[:8], "content": "updated lesson"}, false)
	if !strings.Contains(updated, `"action":"updated"`) {
		t.Fatalf("update=%s", updated)
	}
	checkAccess(1)
	got = call("memory_get", map[string]any{"ids": id}, false)
	if !strings.Contains(got, "updated lesson") {
		t.Fatalf("updated get=%s", got)
	}
	checkAccess(2)
	conflictOnPush.Store(true)
	conflict := call("memory_update", map[string]any{"id": id, "content": "stale update"}, true)
	if !strings.Contains(conflict, `"action":"conflict"`) || !strings.Contains(conflict, `"conflict":`) || !strings.Contains(conflict, `"error":`) {
		t.Fatalf("lost conflict receipt: %s", conflict)
	}
	checkAccess(2)
	if err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		for _, record := range []storage.GatewayMemory{
			{ID: "abcd1111-0000-4000-8000-000000000001", ProjectIdent: "collision-a", ServerRevision: 1, Content: "first collision", MemoryType: "user", ContentHash: "a"},
			{ID: "abcd2222-0000-4000-8000-000000000002", ProjectIdent: "collision-b", ServerRevision: 1, Content: "second collision", MemoryType: "user", ContentHash: "b"},
		} {
			if err := tx.InsertMemory(ctx, record); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := call("memory_get", map[string]any{"ids": "abcd"}, true); !strings.Contains(got, "ambiguous") {
		t.Fatalf("ambiguous lookup=%s", got)
	}
}

func TestNativeMemoryMCPHidesInternalReceipts(t *testing.T) {
	ctx := t.Context()
	store, err := openMCPFixture(ctx, filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.InsertProject(ctx, storage.Project{Ident: "demo", ChannelName: "demo", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	handler, err := gateway.NewHandler(store, "code-symbol-test-secret")
	if err != nil {
		t.Fatal(err)
	}
	id := "a36b4afa-be55-4436-8449-a9bb94df2372"
	// Keep the real gateway for import/get/update. This deterministic search
	// response uses its persisted record so the MCP projection needs no models.
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/projects/demo/memories/search" {
			var record storage.GatewayMemory
			err := store.WithGatewayMemoryTx(r.Context(), func(tx *storage.GatewayMemoryTx) error {
				var found bool
				var err error
				record, found, err = tx.Memory(r.Context(), "demo", id)
				if err == nil && !found {
					return fmt.Errorf("record missing")
				}
				return err
			})
			if err != nil {
				http.Error(w, "fixture failed", 500)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(memory.RetrievalResponse{ProjectIdent: "demo", ModelIdentity: "fixture", Results: []memory.RetrievalResult{{Memory: record, Score: 0.5}}})
			return
		}
		handler.ServeHTTP(w, r)
	}))
	defer host.Close()
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	api, err := client.New(host.URL, "code-symbol-test-secret", host.Client())
	if err != nil {
		t.Fatal(err)
	}
	snapshot := `{"body":"current-memory-marker","content_raw":"internal-old-marker","tags":[],"project":"demo","agent":null,"source_file":null,"memory_type":"user","superseded_by":null,"condenser_version":null,"okf":{"type":"Agent Memory/user","title":"Proof","description":null,"resource":null,"status":"stable","stale_after":null,"generated_by":null,"generated_at":null,"extensions":{},"x-agent-memory":{"id":"` + id + `","memory_type":"user","project":"demo","scope":"project"}},"sources":[{"source_key":"source-0","ordinal":0,"resource":"https://example.test/source","title":"Source title","author":null,"usage_count":null,"usage_window_from":null,"usage_window_to":null,"last_modified":null,"metadata":{}}],"verifications":[{"actor":"reviewer","verified_at":"2026-01-02T00:00:00Z","verification_kind":"review","metadata":{}}],"relationships":[]}`
	sum := sha256.Sum256([]byte(snapshot))
	req := memory.ImportCurrentRequest{SourceNamespace: "fixture", SourceSHA256: strings.Repeat("a", 64), Memories: []memory.ImportCurrentItem{{LegacyID: id, Content: "current-memory-marker", MemoryType: "user", Tags: []string{}, SourceMetadata: json.RawMessage(`{"private":"internal-old-marker"}`), SnapshotJSON: snapshot, SemanticHash: fmt.Sprintf("%x", sum), SourceRevision: 1}}}
	created, err := api.ImportCurrentMemories(ctx, "demo", req)
	if err != nil || created.Results[0].Action != "created" {
		t.Fatalf("import=%+v %v", created, err)
	}
	if err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		record, _, err := tx.Memory(ctx, "demo", id)
		if err != nil {
			return err
		}
		var provenance map[string]json.RawMessage
		if err := json.Unmarshal(record.Provenance.(json.RawMessage), &provenance); err != nil {
			return err
		}
		provenance["user"] = json.RawMessage(`{"large":9007199254740993}`)
		raw, err := json.Marshal(provenance)
		if err != nil {
			return err
		}
		record.Provenance = json.RawMessage(raw)
		return tx.UpdateMemory(ctx, record)
	}); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	if err := config.SaveClient(filepath.Join(home, ".amux", "config.yaml"), config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_CODE_SYMBOL_TEST_KEY"}); err != nil {
		t.Fatal(err)
	}
	session, sessionCtx := connectCodeSymbolMCP(t, home, t.TempDir(), t.TempDir(), true)
	defer session.Close()
	call := func(name string, args any) string {
		t.Helper()
		result, err := session.CallTool(sessionCtx, &sdk.CallToolParams{Name: name, Arguments: args})
		if err != nil || result.IsError {
			t.Fatalf("%s=%+v %v", name, result, err)
		}
		return codeSymbolText(t, result)
	}
	check := func(text string, wants ...string) {
		t.Helper()
		for _, s := range []string{"internal-old-marker", "_amux_legacy_import", "_amux_memory_current"} {
			if strings.Contains(text, s) {
				t.Fatalf("internal field %q leaked: %s", s, text)
			}
		}
		for _, s := range wants {
			if !strings.Contains(text, s) {
				t.Fatalf("missing %q: %s", s, text)
			}
		}
	}
	checkSearch := func(text string) {
		t.Helper()
		var response memory.RetrievalResponse
		if err := json.Unmarshal([]byte(text), &response); err != nil || len(response.Results) != 1 || response.Results[0].Memory.ID != id || response.Results[0].Score != 0.5 {
			t.Fatalf("search result identity/score changed: %s %v", text, err)
		}
	}
	for _, name := range []string{"memory_get", "memory_search"} {
		args := map[string]any{"ids": id}
		if name == "memory_search" {
			args = map[string]any{"query": "current"}
		}
		text := call(name, args)
		check(text, "current-memory-marker", "Source title", "reviewer", "9007199254740993")
		if name == "memory_search" {
			checkSearch(text)
		}
	}
	call("memory_update", map[string]any{"id": id, "content": "updated-memory-marker"})
	for _, name := range []string{"memory_get", "memory_search"} {
		args := map[string]any{"ids": id}
		if name == "memory_search" {
			args = map[string]any{"query": "updated"}
		}
		text := call(name, args)
		check(text, "updated-memory-marker", "Source title", "9007199254740993")
		if name == "memory_search" {
			checkSearch(text)
		}
	}
	raw, err := api.GetMemory(ctx, "demo", id)
	if err != nil {
		t.Fatal(err)
	}
	provenance, err := json.Marshal(raw.Provenance)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(provenance), "_amux_legacy_import") || !strings.Contains(string(provenance), "_amux_memory_current") || !strings.Contains(string(provenance), "internal-old-marker") {
		t.Fatalf("stored receipts lost: %s", provenance)
	}
	call("memory_update", map[string]any{"id": id, "content": "second-updated-marker"})
}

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
