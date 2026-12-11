package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	client "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/storage"
)

func TestNativeMemoryCRUDUsesOneGatewayAcrossScopes(t *testing.T) {
	ctx := t.Context()
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "gateway.db"))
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
