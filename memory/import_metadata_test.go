package memory

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/nitecon/amux/storage"
)

func TestImportCurrentRejectsContradictorySourceMetadataBeforeWrites(t *testing.T) {
	for _, tc := range []struct{ name, metadata string }{
		{"id", `{"id":"b36b4afa-be55-4436-8449-a9bb94df2372"}`},
		{"content", `{"content":"different"}`},
		{"type", `{"memory_type":"project"}`},
		{"tags", `{"tags":"[\"different\"]"}`},
		{"timestamp", `{"created_at":"2020-01-01T00:00:00Z"}`},
		{"project null", `{"project":null}`},
		{"project empty", `{"project":""}`},
		{"superseded", `{"superseded_by":"next"}`},
		{"superseded empty", `{"superseded_by":""}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := searchFixtureStore(t)
			item := importFixture("a36b4afa-be55-4436-8449-a9bb94df2372")
			item.SourceMetadata = json.RawMessage(tc.metadata)
			result, err := ImportCurrent(t.Context(), store, "alpha", ImportCurrentRequest{SourceNamespace: "fixture", SourceSHA256: strings.Repeat("a", 64), Memories: []ImportCurrentItem{item}})
			if err != nil || result.Results[0].Action != "rejected" || result.ServerRevision != 0 {
				t.Fatalf("result=%+v error=%v", result, err)
			}
			if err := store.WithGatewayMemoryTx(t.Context(), func(tx *storage.GatewayMemoryTx) error {
				_, found, err := tx.Memory(t.Context(), "alpha", item.LegacyID)
				if err != nil {
					return err
				}
				if found {
					return fmt.Errorf("rejected record exists")
				}
				_, found, err = tx.MemoryAccess(t.Context(), "alpha", item.LegacyID)
				if err != nil {
					return err
				}
				if found {
					return fmt.Errorf("rejected access exists")
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestImportMetadataAllowsMatchingSourceColumnsAndUnknowns(t *testing.T) {
	item := importFixture("a36b4afa-be55-4436-8449-a9bb94df2372")
	item.SourceMetadata = json.RawMessage(`{"id":"a36b4afa-be55-4436-8449-a9bb94df2372","content":"<>&\u2028","memory_type":null,"tags":null,"project":"__global__","superseded_by":null,"created_at":null,"updated_at":null,"unknown":9007199254740993}`)
	snapshot, err := ParseLegacySnapshot([]byte(item.SnapshotJSON), item.SemanticHash)
	if err != nil {
		t.Fatal(err)
	}
	if err := validateImportMetadata(item, snapshot, "user", false); err != nil {
		t.Fatal(err)
	}
}
