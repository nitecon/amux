package mcp

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/storage"
)

type forgetQueryMCPFixture struct {
	mu           sync.Mutex
	searches     []memory.RetrievalRequest
	searchScopes []string
	pushes       []forgetQueryPush
}

type forgetQueryPush struct {
	project string
	item    memory.PushItem
}

func (f *forgetQueryMCPFixture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer code-symbol-test-secret" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	const prefix = "/v1/projects/"
	if !strings.HasPrefix(r.URL.Path, prefix) {
		http.NotFound(w, r)
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, prefix)
	parts := strings.Split(rest, "/")
	if len(parts) != 3 || parts[1] != "memories" {
		http.NotFound(w, r)
		return
	}
	project, err := url.PathUnescape(parts[0])
	if err != nil {
		http.Error(w, "bad project", http.StatusBadRequest)
		return
	}
	switch {
	case r.Method == http.MethodPost && parts[2] == "search":
		var request memory.RetrievalRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		f.searches = append(f.searches, request)
		f.searchScopes = append(f.searchScopes, project)
		f.mu.Unlock()
		response := memory.RetrievalResponse{ProjectIdent: project, ModelIdentity: "fixture"}
		for i, id := range forgetQueryFixtureIDs(project) {
			response.Results = append(response.Results, memory.RetrievalResult{
				Memory: storage.GatewayMemory{ID: id, ProjectIdent: project, ServerRevision: int64(i + 1), Content: fmt.Sprintf("review candidate %d", i+1)},
				Score:  0.75 - float32(i)/10,
			})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(response)
	case r.Method == http.MethodPost && parts[2] == "push":
		var request struct {
			Memories []memory.PushItem `json:"memories"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || len(request.Memories) != 1 {
			http.Error(w, "invalid push", http.StatusBadRequest)
			return
		}
		item := request.Memories[0]
		f.mu.Lock()
		f.pushes = append(f.pushes, forgetQueryPush{project: project, item: item})
		index := len(f.pushes)
		f.mu.Unlock()
		var result memory.PushResult
		if project == "demo" && index == 2 {
			result = memory.PushResult{Action: "conflict", Conflict: &memory.PushConflict{
				GatewayMemoryID: *item.GatewayMemoryID, RemoteServerRevision: *item.BaseRevision + 1, Reason: "revision_changed",
			}}
		} else {
			revision := *item.BaseRevision + 1
			hash := strings.Repeat("a", 64)
			result = memory.PushResult{Action: "tombstoned", GatewayMemoryID: item.GatewayMemoryID, ServerRevision: &revision, ContentHash: &hash}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(memory.PushResponse{ProjectIdent: project, Results: []memory.PushResult{result}})
	default:
		http.NotFound(w, r)
	}
}

func forgetQueryFixtureIDs(project string) []string {
	if project == memory.GlobalScopeIdent {
		return []string{"c3333333-0000-4000-8000-000000000003"}
	}
	return []string{
		"a1111111-0000-4000-8000-000000000001",
		"b2222222-0000-4000-8000-000000000002",
		"c3333333-0000-4000-8000-000000000003",
	}
}

func TestMemoryForgetQueryToolSchemaAndNativeExtension(t *testing.T) {
	if isMemoryExtra("memory_forget") != true || !isMemoryExtra(memoryForgetQueryTool.Name) {
		t.Fatal("forget MCP tools are not registered in the memory dispatch")
	}
	for _, spec := range memoryExtraSpecs {
		if spec.Name == memoryForgetQueryTool.Name {
			t.Fatal("native query-forget must not be treated as a pinned helper command")
		}
	}
	// The actual nested plan schema is also decoded below to ensure MCP advertises
	// an array of typed entries rather than a flattened string argument.
	var raw map[string]any
	if err := json.Unmarshal(memoryForgetQueryTool.InputSchema, &raw); err != nil {
		t.Fatal(err)
	}
	properties := raw["properties"].(map[string]any)
	planObject := properties["plan"].(map[string]any)
	if raw["type"] != "object" || raw["additionalProperties"] != false || planObject["type"] != "object" || planObject["additionalProperties"] != false {
		t.Fatalf("query-forget schema=%s", memoryForgetQueryTool.InputSchema)
	}
	planProperties := planObject["properties"].(map[string]any)
	items := planProperties["items"].(map[string]any)
	if items["type"] != "array" || items["maxItems"] != float64(5) {
		t.Fatalf("plan.items schema=%v", items)
	}
	itemSpec := items["items"].(map[string]any)
	if itemSpec["type"] != "object" || itemSpec["additionalProperties"] != false {
		t.Fatalf("plan.items.items schema=%v", itemSpec)
	}
}

func TestMemoryForgetQuerySDKPreviewPlanApplyAndValidation(t *testing.T) {
	fixture := &forgetQueryMCPFixture{}
	host := httptest.NewServer(fixture)
	defer host.Close()
	home := t.TempDir()
	if err := config.SaveClient(filepath.Join(home, ".amux", "config.yaml"), config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_CODE_SYMBOL_TEST_KEY"}); err != nil {
		t.Fatal(err)
	}
	session, ctx := connectCodeSymbolMCP(t, home, t.TempDir(), t.TempDir(), true)
	defer session.Close()
	listed, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	var forgetSchema json.RawMessage
	for _, tool := range listed.Tools {
		names = append(names, tool.Name)
		if tool.Name == memoryForgetQueryTool.Name {
			forgetSchema, err = json.Marshal(tool.InputSchema)
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	if forgetSchema == nil || !strings.Contains(string(forgetSchema), `"items"`) {
		t.Fatalf("query-forget missing from SDK catalog or array schema: %s", forgetSchema)
	}

	call := func(args json.RawMessage) (*sdk.CallToolResult, error) {
		t.Helper()
		return session.CallTool(ctx, &sdk.CallToolParams{Name: memoryForgetQueryTool.Name, Arguments: args})
	}
	preview, err := call(json.RawMessage(`{"query":"needle"}`))
	if err != nil || preview.IsError || len(preview.Content) != 1 {
		t.Fatalf("preview=%+v err=%v", preview, err)
	}
	previewText := preview.Content[0].(*sdk.TextContent).Text
	var plan struct {
		ProjectIdent string `json:"project_ident"`
		Query        string `json:"query"`
		Items        []struct {
			ID       string  `json:"id"`
			Revision int64   `json:"revision"`
			Content  string  `json:"content"`
			Score    float32 `json:"score"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(previewText), &plan); err != nil || plan.ProjectIdent != "demo" || plan.Query != "needle" || len(plan.Items) != 3 {
		t.Fatalf("preview plan=%+v text=%s err=%v", plan, previewText, err)
	}
	fixture.mu.Lock()
	if len(fixture.searches) != 1 || fixture.searchScopes[0] != "demo" || fixture.searches[0].OnlyProject != "demo" || fixture.searches[0].Limit != 5 {
		fixture.mu.Unlock()
		t.Fatalf("preview scope/filter=%+v scopes=%v", fixture.searches, fixture.searchScopes)
	}
	fixture.mu.Unlock()
	for _, invalid := range []json.RawMessage{
		json.RawMessage(`{"query":"needle","apply":true}`),
		json.RawMessage(`{"query":"needle","apply":false}`),
		json.RawMessage(`{"query":"needle","plan":null}`),
		json.RawMessage(`{"plan":` + previewText + `}`),
		json.RawMessage(`{"plan":` + previewText + `,"apply":false}`),
		json.RawMessage(`{"plan":` + previewText + `,"apply":true,"id":"` + plan.Items[0].ID + `"}`),
		json.RawMessage(`{"query":"needle","unexpected":true}`),
		json.RawMessage(`{"scope":null,"query":"needle"}`),
	} {
		result, callErr := call(invalid)
		if callErr != nil || result == nil || !result.IsError {
			t.Fatalf("invalid args %s result=%+v err=%v", invalid, result, callErr)
		}
	}
	wrongScope, err := call(json.RawMessage(`{"scope":"global","plan":` + previewText + `,"apply":true}`))
	if err != nil || !wrongScope.IsError {
		t.Fatalf("mismatched scope result=%+v err=%v", wrongScope, err)
	}
	fixture.mu.Lock()
	searchCountBeforeApply := len(fixture.searches)
	pushCountBeforeApply := len(fixture.pushes)
	fixture.mu.Unlock()
	if searchCountBeforeApply != 1 || pushCountBeforeApply != 0 {
		t.Fatalf("invalid operations caused I/O: searches=%d pushes=%d", searchCountBeforeApply, pushCountBeforeApply)
	}

	args, err := json.Marshal(map[string]any{"plan": json.RawMessage(previewText), "apply": true})
	if err != nil {
		t.Fatal(err)
	}
	applied, err := call(args)
	if err != nil || applied == nil || !applied.IsError || len(applied.Content) != 1 {
		t.Fatalf("partial apply result=%+v err=%v", applied, err)
	}
	var outcome struct {
		ProjectIdent string `json:"project_ident"`
		Items        []struct {
			ID       string `json:"id"`
			Revision int64  `json:"revision"`
			Action   string `json:"action"`
			Error    string `json:"error"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(applied.Content[0].(*sdk.TextContent).Text), &outcome); err != nil || len(outcome.Items) != 3 {
		t.Fatalf("partial apply body=%s result=%+v err=%v", applied.Content[0].(*sdk.TextContent).Text, outcome, err)
	}
	wantActions := []string{"deleted", "conflict", "not_attempted"}
	for i, item := range outcome.Items {
		if item.ID != plan.Items[i].ID || item.Revision != plan.Items[i].Revision || item.Action != wantActions[i] {
			t.Fatalf("outcome[%d]=%+v, want action %q with preview identity/revision", i, item, wantActions[i])
		}
	}
	if outcome.Items[1].Error == "" {
		t.Fatal("conflict outcome lost its error detail")
	}
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if len(fixture.searches) != 1 || len(fixture.pushes) != 2 {
		t.Fatalf("apply re-queried or retried: searches=%d pushes=%d", len(fixture.searches), len(fixture.pushes))
	}
	for i, pushed := range fixture.pushes {
		if pushed.project != "demo" || pushed.item.GatewayMemoryID == nil || *pushed.item.GatewayMemoryID != plan.Items[i].ID || pushed.item.BaseRevision == nil || *pushed.item.BaseRevision != plan.Items[i].Revision || !pushed.item.Deleted {
			t.Fatalf("push[%d]=%+v does not match reviewed item", i, pushed)
		}
	}
}

func TestMemoryForgetQueryUnboundRequiresExplicitGlobalScope(t *testing.T) {
	fixture := &forgetQueryMCPFixture{}
	host := httptest.NewServer(fixture)
	defer host.Close()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_CODE_SYMBOL_TEST_KEY", "code-symbol-test-secret")
	t.Setenv("AMUX_BUNDLED_DIR", t.TempDir())
	t.Setenv("AMUX_DESKTOP_GUIDANCE", "")
	if err := config.SaveClient(filepath.Join(home, ".amux", "config.yaml"), config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_CODE_SYMBOL_TEST_KEY"}); err != nil {
		t.Fatal(err)
	}
	session, ctx := startUnboundFixtureWithGit(t, t.TempDir(), checkoutTestGit{})
	defer session.Close()
	call := func(raw string) *sdk.CallToolResult {
		t.Helper()
		result, err := session.CallTool(ctx, &sdk.CallToolParams{Name: memoryForgetQueryTool.Name, Arguments: json.RawMessage(raw)})
		if err != nil {
			t.Fatalf("call %s: %v", raw, err)
		}
		return result
	}
	if result := call(`{"query":"needle"}`); !result.IsError {
		t.Fatalf("unbound project preview unexpectedly succeeded: %+v", result)
	}
	global := call(`{"scope":"global","query":"needle"}`)
	if global.IsError || len(global.Content) != 1 {
		t.Fatalf("explicit global preview=%+v", global)
	}
	var plan map[string]any
	if err := json.Unmarshal([]byte(global.Content[0].(*sdk.TextContent).Text), &plan); err != nil || plan["project_ident"] != memory.GlobalScopeIdent {
		t.Fatalf("global plan=%v err=%v", plan, err)
	}
	applyArgs, err := json.Marshal(map[string]any{"scope": "global", "plan": json.RawMessage(global.Content[0].(*sdk.TextContent).Text), "apply": true})
	if err != nil {
		t.Fatal(err)
	}
	globalApply, err := session.CallTool(ctx, &sdk.CallToolParams{Name: memoryForgetQueryTool.Name, Arguments: json.RawMessage(applyArgs)})
	if err != nil || globalApply.IsError {
		t.Fatalf("explicit global apply=%+v text=%q err=%v", globalApply, codeSymbolText(t, globalApply), err)
	}
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if len(fixture.searchScopes) != 1 || fixture.searchScopes[0] != memory.GlobalScopeIdent || fixture.searches[0].OnlyProject != memory.GlobalScopeIdent || len(fixture.pushes) != 1 || fixture.pushes[0].project != memory.GlobalScopeIdent {
		t.Fatalf("unbound search/write scopes=%v/%+v, want only explicit global", fixture.searchScopes, fixture.pushes)
	}
}
