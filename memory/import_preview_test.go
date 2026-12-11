package memory

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestLegacyImportPreviewDoesNotExposeContent(t *testing.T) {
	secret := "private-content-marker"
	id := "a36b4afa-be55-4436-8449-a9bb94df2372"
	target := "b36b4afa-be55-4436-8449-a9bb94df2372"
	base := int64(7)
	source := &LegacyMemorySource{SHA256: strings.Repeat("a", 64), Memories: map[string]LegacyMemory{id: {Fields: map[string]any{"secret": secret}}}}
	plan := []LegacyImportBatch{{ProjectIdent: "fixture", Request: ImportCurrentRequest{Memories: []ImportCurrentItem{{LegacyID: id, GatewayID: &target, BaseRevision: &base, Content: secret, SnapshotJSON: secret, SourceMetadata: json.RawMessage(`{"secret":"` + secret + `"}`)}}}}}
	preview := PreviewLegacyMemory(source, plan)
	wire, err := json.Marshal(preview)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(wire), secret) {
		t.Fatalf("preview leaked content: %s", wire)
	}
	if preview.Count != 1 || len(preview.Scopes) != 1 || preview.Scopes[0].Count != 1 || preview.Scopes[0].Records[0].Mode != "explicit_mapping" || *preview.Scopes[0].Records[0].GatewayID != target || *preview.Scopes[0].Records[0].BaseRevision != 7 {
		t.Fatalf("preview: %+v", preview)
	}
}
