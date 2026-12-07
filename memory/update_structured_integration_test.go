package memory_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/storage"
)

func TestStructuredMemoryUpdateThroughGateway(t *testing.T) {
	store, client, _ := currentMemoryGateway(t, "structured-key")
	if err := store.InsertProject(t.Context(), storage.Project{Ident: "structured", ChannelName: "structured", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	id := "a36b4afa-be55-4436-8449-a9bb94df2372"
	snapshot := `{"body":"original body","content_raw":null,"tags":null,"project":"__global__","agent":null,"source_file":null,"memory_type":"user","superseded_by":null,"condenser_version":null,"okf":{"type":"Agent Memory/user","title":"Original","description":null,"resource":null,"status":"stable","stale_after":null,"generated_by":null,"generated_at":null,"extensions":{},"x-agent-memory":{"id":"` + id + `","memory_type":"user","project":"__global__","scope":"global"}},"sources":[],"verifications":[],"relationships":[]}`
	sum := sha256.Sum256([]byte(snapshot))
	req := memory.ImportCurrentRequest{SourceNamespace: "fixture", SourceSHA256: strings.Repeat("a", 64), Memories: []memory.ImportCurrentItem{{LegacyID: id, Content: "original body", MemoryType: "user", Tags: []string{}, SourceMetadata: json.RawMessage(`{"other":9007199254740993}`), SnapshotJSON: snapshot, SemanticHash: fmt.Sprintf("%x", sum), SourceRevision: 1}}}
	response, err := client.ImportCurrentMemories(t.Context(), "structured", req)
	if err != nil || response.Results[0].Action != "created" {
		t.Fatalf("import=%+v %v", response, err)
	}
	body := "updated body over gateway"
	result, err := memory.UpdateCurrent(t.Context(), client, "structured", id, &body, nil, nil)
	if err != nil || result.Action != "updated" {
		t.Fatalf("update=%+v %v", result, err)
	}
	current, err := memory.CurrentRecord(t.Context(), client, "structured", id)
	if err != nil || current.Content != body || current.ServerRevision != 2 {
		t.Fatalf("current=%+v %v", current, err)
	}
	document, err := memory.CurrentOKFDocument(t.Context(), client, "structured", id)
	if err != nil || !strings.Contains(document, body) || !strings.Contains(document, id) || !strings.Contains(document, "structured") {
		t.Fatalf("document=%q err=%v", document, err)
	}
	retry, err := client.ImportCurrentMemories(t.Context(), "structured", req)
	if err != nil || retry.Results[0].Action != "conflict" {
		t.Fatalf("stale reimport=%+v %v", retry, err)
	}
}
