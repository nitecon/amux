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

func TestPlainImportBootstrapKeepsCurrentDescriptionAndScrubsOldReceipt(t *testing.T) {
	ctx := t.Context()
	store := searchFixtureStore(t)
	item := importFixture("a36b4afa-be55-4436-8449-a9bb94df2372")
	item.SnapshotJSON, item.SemanticHash, item.SourceRevision = "", "", 0
	content, _ := json.Marshal(item.Content)
	item.SourceMetadata = json.RawMessage(`{"content":` + string(content) + `,"content_raw":"old raw","agent":"source agent","source_file":"source path.md","unknown":{"n":9007199254740993}}`)
	req := ImportCurrentRequest{SourceNamespace: "fixture", SourceSHA256: strings.Repeat("a", 64), Memories: []ImportCurrentItem{item}}
	created, err := ImportCurrent(ctx, store, "alpha", req)
	if err != nil || created.Results[0].Action != "created" {
		t.Fatalf("import=%+v err=%v", created, err)
	}
	base := *created.Results[0].ServerRevision
	document := "---\ntype: Agent Memory/user\ntitle: Updated\n---\nnew content\n"
	updated, err := CreateOrBootstrapOKF(ctx, store, "alpha", OKFCreateRequest{GatewayMemoryID: item.LegacyID, BaseRevision: &base, Document: document})
	if err != nil {
		t.Fatal(err)
	}
	gateway := &structuredFixtureTransport{store: store}
	record, err := CurrentRecord(ctx, gateway, "alpha", item.LegacyID)
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]json.RawMessage
	var receipt importProvenance
	if json.Unmarshal(gatewayMemoryProvenance(record.Provenance), &root) != nil || json.Unmarshal(root[importProvenanceKey], &receipt) != nil {
		t.Fatal("missing provenance")
	}
	_, snapshot, ok, err := currentSnapshotFromProvenance(record, "alpha", root)
	if err != nil || !ok {
		t.Fatalf("snapshot=%v err=%v", ok, err)
	}
	if string(snapshot.Fields["agent"]) != `"source agent"` || string(snapshot.Fields["source_file"]) != `"source path.md"` {
		t.Errorf("current metadata lost: %s", snapshot.Raw)
	}
	agent, err := currentDescriptiveAgent(record)
	if err != nil || agent == nil || *agent != "source agent" || record.SourceAgentID != nil {
		t.Fatalf("agent=%v authenticated=%v err=%v", agent, record.SourceAgentID, err)
	}
	filtered, err := FilterCurrentRecords(ctx, gateway, "alpha", CurrentFilter{Agent: agent})
	if err != nil || len(filtered) != 1 || filtered[0].ID != item.LegacyID {
		t.Fatalf("filter=%+v err=%v", filtered, err)
	}
	if _, err := CurrentOKFDocument(ctx, gateway, "alpha", item.LegacyID); err != nil {
		t.Fatalf("get: %v", err)
	}
	copied, err := prepareMemoryCopy(record, "alpha", record.ServerRevision+1, "b36b4afa-be55-4436-8449-a9bb94df2372")
	if err != nil {
		t.Fatal(err)
	}
	var copiedRoot map[string]json.RawMessage
	if err := json.Unmarshal(gatewayMemoryProvenance(copied.Provenance), &copiedRoot); err != nil {
		t.Fatal(err)
	}
	_, copiedSnapshot, ok, err := currentSnapshotFromProvenance(copied, "alpha", copiedRoot)
	if err != nil || !ok || string(copiedSnapshot.Fields["agent"]) != `"source agent"` || string(copiedSnapshot.Fields["source_file"]) != `"source path.md"` {
		t.Fatalf("copy metadata snapshot=%+v err=%v", copiedSnapshot, err)
	}
	var metadata map[string]json.RawMessage
	stamp := receipt.Sources["fixture:"+item.LegacyID]
	if err := json.Unmarshal(stamp.Metadata, &metadata); err != nil {
		t.Fatal(err)
	}
	if metadata["content"] != nil || metadata["content_raw"] != nil || metadata["agent"] != nil || metadata["source_file"] != nil {
		t.Errorf("stale source data retained: %s", stamp.Metadata)
	}
	if string(metadata["unknown"]) != `{"n":9007199254740993}` || stamp.AccessCount == nil || *stamp.AccessCount != 7 || stamp.Revision != base || updated.ServerRevision <= base {
		t.Errorf("receipt corrupted: %+v", stamp)
	}
}

func TestBootstrapPlainDescriptionPresenceAndFences(t *testing.T) {
	for _, tc := range []struct {
		name, metadata, wantAgent, wantFile string
		stale, conflict, malformed          bool
	}{
		{name: "absent", metadata: `{}`, wantAgent: `null`, wantFile: `null`},
		{name: "null", metadata: `{"agent":null,"source_file":null}`, wantAgent: `null`, wantFile: `null`},
		{name: "empty", metadata: `{"agent":"","source_file":""}`, wantAgent: `""`, wantFile: `""`},
		{name: "stale", metadata: `{"agent":"old"}`, wantAgent: `null`, wantFile: `null`, stale: true},
		{name: "conflict", metadata: `{"agent":"one","source_file":"file"}`, conflict: true},
		{name: "malformed", metadata: `{"agent":123}`, malformed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			store := searchFixtureStore(t)
			item := importFixture("a36b4afa-be55-4436-8449-a9bb94df2372")
			item.SnapshotJSON, item.SemanticHash, item.SourceRevision = "", "", 0
			item.SourceMetadata = json.RawMessage(tc.metadata)
			created, err := ImportCurrent(ctx, store, "alpha", ImportCurrentRequest{SourceNamespace: "fixture", SourceSHA256: strings.Repeat("a", 64), Memories: []ImportCurrentItem{item}})
			if err != nil || created.Results[0].Action != "created" {
				t.Fatalf("import=%+v err=%v", created, err)
			}
			base := *created.Results[0].ServerRevision
			gateway := &structuredFixtureTransport{store: store}
			if tc.stale {
				body := "later"
				result, err := UpdateCurrent(ctx, gateway, "alpha", item.LegacyID, &body, nil, nil)
				if err != nil {
					t.Fatal(err)
				}
				base = *result.ServerRevision
			}
			if tc.conflict {
				if err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
					record, found, err := tx.Memory(ctx, "alpha", item.LegacyID)
					if err != nil || !found {
						return fmt.Errorf("record found=%v err=%v", found, err)
					}
					var root map[string]json.RawMessage
					var provenance importProvenance
					if err = json.Unmarshal(gatewayMemoryProvenance(record.Provenance), &root); err != nil {
						return err
					}
					if err = json.Unmarshal(root[importProvenanceKey], &provenance); err != nil {
						return err
					}
					other := provenance.Sources["fixture:"+item.LegacyID]
					other.Metadata = json.RawMessage(`{"agent":"two","source_file":"file"}`)
					provenance.Sources["other:"+item.LegacyID] = other
					root[importProvenanceKey], err = json.Marshal(provenance)
					if err != nil {
						return err
					}
					raw, err := json.Marshal(root)
					if err != nil {
						return err
					}
					record.Provenance = json.RawMessage(raw)
					return tx.UpdateMemory(ctx, record)
				}); err != nil {
					t.Fatal(err)
				}
			}
			document := "---\ntype: Agent Memory/user\n---\nunchanged semantic body\n"
			if tc.stale {
				document = "---\ntype: Agent Memory/user\n---\nlater"
			}
			got, err := CreateOrBootstrapOKF(ctx, store, "alpha", OKFCreateRequest{GatewayMemoryID: item.LegacyID, BaseRevision: &base, Document: document})
			if tc.conflict || tc.malformed {
				if err == nil {
					t.Fatalf("accepted %s: %+v", tc.name, got)
				}
				record, e := CurrentRecord(ctx, gateway, "alpha", item.LegacyID)
				if e != nil || record.ServerRevision != base || len(record.OKF) != 0 {
					t.Fatalf("failed bootstrap changed record %+v err=%v", record, e)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			record, err := CurrentRecord(ctx, gateway, "alpha", item.LegacyID)
			if err != nil {
				t.Fatal(err)
			}
			var root map[string]json.RawMessage
			if err = json.Unmarshal(gatewayMemoryProvenance(record.Provenance), &root); err != nil {
				t.Fatal(err)
			}
			_, snapshot, ok, err := currentSnapshotFromProvenance(record, "alpha", root)
			if err != nil || !ok {
				t.Fatalf("snapshot ok=%v err=%v", ok, err)
			}
			if string(snapshot.Fields["agent"]) != tc.wantAgent || string(snapshot.Fields["source_file"]) != tc.wantFile {
				t.Fatalf("agent=%s file=%s", snapshot.Fields["agent"], snapshot.Fields["source_file"])
			}
			if tc.stale {
				if record.Content != "later" {
					t.Fatalf("current body changed: %q", record.Content)
				}
				var receipt importProvenance
				if err := json.Unmarshal(root[importProvenanceKey], &receipt); err != nil {
					t.Fatal(err)
				}
				stamp := receipt.Sources["fixture:"+item.LegacyID]
				if strings.Contains(string(stamp.Metadata), "old") || stamp.SnapshotJSON != "" {
					t.Fatalf("revived stale receipt: %+v", stamp)
				}
			}
		})
	}
}
