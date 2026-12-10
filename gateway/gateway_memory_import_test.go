package gateway

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/memory"
)

func TestCurrentMemoryImportClientGateway(t *testing.T) {
	_, handler := taskAPI(t)
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	gateway, err := client.New(server.URL, "task-key", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	id := "a36b4afa-be55-4436-8449-a9bb94df2372"
	snapshot := `{"body":"<>& ","content_raw":null,"tags":[],"project":null,"agent":null,"source_file":null,"memory_type":"user","superseded_by":null,"condenser_version":null,"okf":{"type":"Agent Memory/user","title":null,"description":null,"resource":null,"status":"stable","stale_after":null,"generated_by":null,"generated_at":null,"extensions":{"big":9007199254740993},"x-agent-memory":{"id":"` + id + `","memory_type":"user","project":null,"scope":"unscoped"}},"sources":[],"verifications":[],"relationships":[]}`
	sum := sha256.Sum256([]byte(snapshot))
	count := int64(2)
	request := memory.ImportCurrentRequest{SourceNamespace: "fixture", SourceSHA256: strings.Repeat("a", 64), Memories: []memory.ImportCurrentItem{{LegacyID: id, Content: "<>& ", MemoryType: "user", Tags: []string{}, SourceMetadata: json.RawMessage(`{"count":9007199254740993}`), SnapshotJSON: snapshot, SemanticHash: fmt.Sprintf("%x", sum), SourceRevision: 1, AccessCount: &count}}}
	for _, want := range []string{"created", "unchanged"} {
		response, err := gateway.ImportCurrentMemories(t.Context(), "tasks", request)
		if err != nil || len(response.Results) != 1 || response.Results[0].Action != want {
			t.Fatalf("import %s: %+v %v", want, response, err)
		}
	}
	record, err := gateway.GetMemory(t.Context(), "tasks", id)
	if err != nil || record.ID != id || record.Content != "<>& " || record.ServerRevision != 1 {
		t.Fatalf("current: %+v %v", record, err)
	}
	var provenance map[string]json.RawMessage
	if err := json.Unmarshal(record.Provenance.(json.RawMessage), &provenance); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(provenance["_amux_legacy_import"]), "9007199254740993") {
		t.Fatal("large source number lost")
	}
	wrongKey, err := client.New(server.URL, "wrong", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wrongKey.ImportCurrentMemories(t.Context(), "tasks", request); err == nil {
		t.Fatal("unauthenticated import accepted")
	}
}
