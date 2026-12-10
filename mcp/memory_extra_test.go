package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/storage"
)

func TestNativeMemoryExtraToolsPrivateGateway(t *testing.T) {
	ctx := t.Context()
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for _, project := range []string{"demo", "foreign"} {
		if err = store.InsertProject(ctx, storage.Project{Ident: project, ChannelName: project, Kind: "adhoc"}); err != nil {
			t.Fatal(err)
		}
	}
	handler, err := gateway.NewHandler(store, "code-symbol-test-secret")
	if err != nil {
		t.Fatal(err)
	}
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	host := httptest.NewServer(handler)
	defer host.Close()
	home := t.TempDir()
	if err = config.SaveClient(filepath.Join(home, ".amux", "config.yaml"), config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_CODE_SYMBOL_TEST_KEY"}); err != nil {
		t.Fatal(err)
	}
	session, sessionCtx := connectCodeSymbolMCP(t, home, t.TempDir(), t.TempDir(), true)
	defer session.Close()
	tools, err := session.ListTools(sessionCtx, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{}
	for _, s := range memoryExtraSpecs {
		want[s.Name] = true
	}
	want[memoryForgetQueryTool.Name] = true
	for _, tool := range tools.Tools {
		delete(want, tool.Name)
	}
	if len(want) != 0 {
		t.Fatalf("missing tools: %v", want)
	}
	call := func(name string, args any, fail bool) string {
		t.Helper()
		r, e := session.CallTool(sessionCtx, &sdk.CallToolParams{Name: name, Arguments: args})
		if e != nil || r.IsError != fail {
			t.Fatalf("%s: %+v %v", name, r, e)
		}
		return codeSymbolText(t, r)
	}
	var created memory.PushResult
	text := call("memory_store", map[string]any{"content": "synthetic useful memory", "tags": "one"}, false)
	if json.Unmarshal([]byte(text), &created) != nil || created.GatewayMemoryID == nil || created.ServerRevision == nil {
		t.Fatalf("store %s", text)
	}
	id := *created.GatewayMemoryID
	if got := call("memory_recall", map[string]any{"tags": "one", "limit": 1}, false); !strings.Contains(got, id) {
		t.Fatalf("recall %s", got)
	}
	if got := call("memory_recall", map[string]any{"agent": ""}, false); strings.Contains(got, id) {
		t.Fatalf("empty descriptive agent unexpectedly matched: %s", got)
	}
	if got := call("memory_okf_get", map[string]any{"target": id}, false); !strings.Contains(got, "synthetic useful memory") {
		t.Fatalf("get %q", got)
	}
	if got := call("memory_okf_list", map[string]any{"bundle": "okf+memory://project/demo/", "path": "/memories", "limit": 10}, false); !strings.Contains(got, id) {
		t.Fatalf("list %s", got)
	}
	call("memory_okf_list", map[string]any{"bundle": "okf+memory://project/foreign/"}, true)
	call("memory_recall", map[string]any{"project": "foreign"}, true)
	call("memory_context", map[string]any{"description": "fixture", "limit": -1}, true)
	call("memory_okf_get", map[string]any{"target": "memory://project/foreign/" + id}, true)
	call("memory_forget", map[string]any{"id": "ffffffff-ffff-4fff-8fff-ffffffffffff"}, true)
	call("memory_okf_graph", map[string]any{"target": id, "depth": 1, "limit": 5}, false)
	call("memory_okf_graph", map[string]any{"target": id, "direction": "invalid"}, true)
	doc := "---\ntype: Agent Memory/user\n---\nnew synthetic memory"
	preview := call("memory_okf_put", map[string]any{"bundle": "okf+memory://project/demo/", "content": doc}, false)
	if !strings.Contains(preview, `"dry_run":true`) {
		t.Fatalf("put preview %s", preview)
	}
	applied := call("memory_okf_put", map[string]any{"bundle": "okf+memory://project/demo/", "content": doc, "dry_run": false}, false)
	var put memory.OKFPutResult
	if json.Unmarshal([]byte(applied), &put) != nil || !put.Created || put.GatewayMemoryID == "" {
		t.Fatalf("put %s", applied)
	}
	copyArgs := map[string]any{"id": id[:8], "to": memory.GlobalScopeIdent, "base_revision": *created.ServerRevision}
	call("memory_copy", map[string]any{"id": id, "to": memory.GlobalScopeIdent, "base_revision": *created.ServerRevision + 100, "dry_run": false}, true)
	var cp memory.CopyResponse
	if got := call("memory_copy", copyArgs, false); json.Unmarshal([]byte(got), &cp) != nil || !cp.DryRun || cp.Count != 1 || cp.Items[0].GatewayMemoryID != "" {
		t.Fatalf("copy preview %s", got)
	}
	copyArgs["dry_run"] = false
	if got := call("memory_copy", copyArgs, false); json.Unmarshal([]byte(got), &cp) != nil || cp.DryRun || cp.Count != 1 || cp.Items[0].GatewayMemoryID == "" {
		t.Fatalf("copy apply %s", got)
	}
	move := call("memory_move", map[string]any{"id": cp.Items[0].GatewayMemoryID, "scope": "global", "to": "demo", "base_revision": cp.Items[0].ServerRevision}, false)
	if !strings.Contains(move, `"action":"moved"`) {
		t.Fatalf("move %s", move)
	}
	call("memory_move", map[string]any{"id": id, "to": "foreign", "base_revision": *created.ServerRevision}, true)
	if got := call("memory_prune", map[string]any{}, false); !strings.Contains(got, `"dry_run":true`) {
		t.Fatalf("prune %s", got)
	}
	if got := call("memory_forget", map[string]any{"id": put.GatewayMemoryID[:8]}, false); !strings.Contains(got, `"action":"tombstoned"`) {
		t.Fatalf("forget %s", got)
	}
	call("memory_okf_get", map[string]any{"target": put.GatewayMemoryID}, true)
	scopeClock := func(project string) int64 {
		t.Helper()
		got := call("memory_projects", map[string]any{"format": "json"}, false)
		var inventory memory.ProjectsResponse
		if err := json.Unmarshal([]byte(got), &inventory); err != nil {
			t.Fatal(err)
		}
		for _, entry := range inventory.Projects {
			if entry.ProjectIdent == project {
				return entry.ServerRevision
			}
		}
		t.Fatalf("missing project %s in %s", project, got)
		return 0
	}
	clock := scopeClock("demo")
	var remaining []storage.GatewayMemory
	if got := call("memory_recall", map[string]any{}, false); json.Unmarshal([]byte(got), &remaining) != nil {
		t.Fatalf("recall=%s", got)
	}
	var maxLive int64
	for _, record := range remaining {
		if record.ServerRevision > maxLive {
			maxLive = record.ServerRevision
		}
	}
	if clock <= maxLive {
		t.Fatalf("scope clock=%d does not exceed latest live revision=%d after deletion", clock, maxLive)
	}
	call("memory_move", map[string]any{"to": memory.GlobalScopeIdent, "base_revision": clock}, true)
	call("memory_move", map[string]any{"id": id, "all": true, "to": memory.GlobalScopeIdent, "base_revision": clock}, true)
	call("memory_move", map[string]any{"id": id, "apply": true, "to": memory.GlobalScopeIdent, "base_revision": clock}, true)
	bulkArgs := map[string]any{"all": true, "to": memory.GlobalScopeIdent, "base_revision": clock}
	var bulk memory.MoveScopeResponse
	if got := call("memory_move", bulkArgs, false); json.Unmarshal([]byte(got), &bulk) != nil || !bulk.DryRun || bulk.Count != 2 || bulk.SourceRevision != clock {
		t.Fatalf("scope move preview %s", got)
	}
	if scopeClock("demo") != clock {
		t.Fatal("scope move preview changed source revision")
	}
	bulkArgs["apply"] = true
	if got := call("memory_move", bulkArgs, false); json.Unmarshal([]byte(got), &bulk) != nil || bulk.DryRun || bulk.Count != 2 || bulk.SourceRevision <= clock {
		t.Fatalf("scope move apply %s", got)
	}
	if err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		for _, movedID := range []string{id, cp.Items[0].GatewayMemoryID} {
			if _, found, err := tx.Memory(ctx, "demo", movedID); err != nil || found {
				return fmt.Errorf("old scope still has %s: found=%v err=%v", movedID, found, err)
			}
			if _, found, err := tx.Memory(ctx, memory.GlobalScopeIdent, movedID); err != nil || !found {
				return fmt.Errorf("destination lost stable ID %s: found=%v err=%v", movedID, found, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	call("memory_move", bulkArgs, true) // The old scope clock cannot replay a completed move.
	local, localCtx := connectCodeSymbolMCP(t, home, t.TempDir(), t.TempDir(), false)
	defer local.Close()
	unbound, err := local.CallTool(localCtx, &sdk.CallToolParams{Name: "memory_recall", Arguments: map[string]any{}})
	if err != nil || !unbound.IsError || !strings.Contains(codeSymbolText(t, unbound), "Git checkout") {
		t.Fatalf("unbound missing checkout: %+v %v", unbound, err)
	}
	unbound, err = local.CallTool(localCtx, &sdk.CallToolParams{Name: "memory_move", Arguments: map[string]any{
		"all": true, "scope": "global", "to": memory.GlobalScopeIdent, "base_revision": scopeClock(memory.GlobalScopeIdent),
	}})
	if err != nil || unbound.IsError || !strings.Contains(codeSymbolText(t, unbound), `"dry_run":true`) {
		t.Fatalf("unbound global move preview: %+v %v", unbound, err)
	}
	wrongHandler, err := gateway.NewHandler(store, "different-key")
	if err != nil {
		t.Fatal(err)
	}
	defer wrongHandler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	wrongHost := httptest.NewServer(wrongHandler)
	defer wrongHost.Close()
	wrongHome := t.TempDir()
	if err = config.SaveClient(filepath.Join(wrongHome, ".amux", "config.yaml"), config.Client{GatewayEndpoint: wrongHost.URL, APIKeyEnv: "AMUX_CODE_SYMBOL_TEST_KEY"}); err != nil {
		t.Fatal(err)
	}
	wrong, wrongCtx := connectCodeSymbolMCP(t, wrongHome, t.TempDir(), t.TempDir(), true)
	defer wrong.Close()
	denied, err := wrong.CallTool(wrongCtx, &sdk.CallToolParams{Name: "memory_recall", Arguments: map[string]any{}})
	if err != nil || !denied.IsError || !strings.Contains(codeSymbolText(t, denied), "401") {
		t.Fatalf("unauthorized recall: %+v %v", denied, err)
	}
}
