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
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	client "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/storage"
)

func TestNativeMemoryMCPHidesInternalReceipts(t *testing.T) {
	ctx := t.Context()
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "gateway.db"))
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
