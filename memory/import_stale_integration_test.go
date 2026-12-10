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

func TestImportedReceiptsCleanedThroughGatewayMutations(t *testing.T) {
	for i, operation := range []string{"put", "enrich", "move"} {
		t.Run(operation, func(t *testing.T) {
			ctx := t.Context()
			store, client, _ := currentMemoryGateway(t, "cleanup-key")
			for _, project := range []string{"alpha", "beta"} {
				if err := store.InsertProject(ctx, storage.Project{Ident: project, ChannelName: project, Kind: "adhoc"}); err != nil {
					t.Fatal(err)
				}
			}
			id := fmt.Sprintf("a36b4afa-be55-4436-8449-a9bb94df237%d", i)
			body := "Original useful body. See https://example.test/docs"
			snapshot := `{"body":"` + body + `","content_raw":null,"tags":null,"project":"alpha","agent":null,"source_file":null,"memory_type":"user","superseded_by":null,"condenser_version":null,"okf":{"type":"Agent Memory/user","title":"Original","description":null,"resource":null,"status":"stable","stale_after":null,"generated_by":null,"generated_at":null,"extensions":{},"x-agent-memory":{"id":"` + id + `","memory_type":"user","project":"alpha","scope":"project"}},"sources":[],"verifications":[],"relationships":[]}`
			hash := sha256.Sum256([]byte(snapshot))
			count := int64(5)
			req := memory.ImportCurrentRequest{SourceNamespace: "fixture", SourceSHA256: strings.Repeat("b", 64), Memories: []memory.ImportCurrentItem{{LegacyID: id, Content: body, MemoryType: "user", Tags: []string{}, SourceMetadata: json.RawMessage(`{"content":"` + body + `","content_raw":"old raw","unknown":9007199254740993,"access_count":5}`), SnapshotJSON: snapshot, SemanticHash: fmt.Sprintf("%x", hash), SourceRevision: 1, AccessCount: &count}}}
			created, err := client.ImportCurrentMemories(ctx, "alpha", req)
			if err != nil || created.Results[0].Action != "created" {
				t.Fatalf("import=%+v %v", created, err)
			}
			project := "alpha"
			switch operation {
			case "put":
				document := "---\ntype: Agent Memory/user\ntitle: Updated\n---\nChanged content\n"
				result, err := memory.PutCurrentOKF(ctx, client, "alpha", id, nil, strings.NewReader(document), false)
				if err != nil || !result.Changed {
					t.Fatalf("put=%+v %v", result, err)
				}
			case "enrich":
				result, err := memory.EnrichCurrent(ctx, client, "alpha", []string{id}, true)
				if err != nil || result.Items[0].Action != "enriched" {
					t.Fatalf("enrich=%+v %v", result, err)
				}
			case "move":
				result, err := client.MoveMemory(ctx, "alpha", id, "beta", *created.Results[0].ServerRevision)
				if err != nil || result.Action != "moved" {
					t.Fatalf("move=%+v %v", result, err)
				}
				project = "beta"
			}
			record, err := memory.CurrentRecord(ctx, client, project, id)
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(record.Provenance)
			var receipt struct {
				Import struct {
					Sources map[string]struct {
						Snapshot string                     `json:"snapshot_json"`
						Metadata map[string]json.RawMessage `json:"metadata"`
						Access   *int64                     `json:"access_count"`
					} `json:"sources"`
				} `json:"_amux_legacy_import"`
				Current struct {
					Snapshot string `json:"snapshot_json"`
				} `json:"_amux_memory_current"`
			}
			if err := json.Unmarshal(raw, &receipt); err != nil {
				t.Fatal(err)
			}
			stamp := receipt.Import.Sources["fixture:"+id]
			if stamp.Snapshot != "" || stamp.Metadata["content"] != nil || stamp.Metadata["content_raw"] != nil || string(stamp.Metadata["unknown"]) != "9007199254740993" || stamp.Access == nil || *stamp.Access != 5 || stamp.Snapshot == receipt.Current.Snapshot || receipt.Current.Snapshot == "" {
				t.Fatalf("receipt=%s", raw)
			}
		})
	}
}
