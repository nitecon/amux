package memory

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nitecon/amux/storage"
)

func TestScrubStaleImportBodiesPreservesReceiptsAndOpaqueFields(t *testing.T) {
	raw := json.RawMessage(`{"other":{"n":9007199254740993},"_amux_legacy_import":{"kind":"agent-memory-import-v1","extra":{"n":9007199254740993},"sources":{"current":{"gateway_revision":9,"snapshot_json":"CURRENT","metadata":{"content":"CURRENT","content_raw":"CURRENT_RAW","agent":"current agent","source_file":"current path","condenser_version":"current condenser","superseded_by":"current target","extra":1},"other":"keep"},"stale":{"gateway_revision":8,"snapshot_json":"OLD","semantic_hash":"hash","access_count":4,"metadata":{"content":"OLD","content_raw":"OLD_RAW","agent":"old agent","source_file":"old path","condenser_version":"old condenser","superseded_by":"old target","extra":{"n":9007199254740993}},"other":"keep"}}}}`)
	cleaned, err := scrubStaleImportBodies(raw, 9, false)
	if err != nil {
		t.Fatal(err)
	}
	var before, after map[string]any
	d := func(b []byte, target *map[string]any) {
		dec := json.NewDecoder(strings.NewReader(string(b)))
		dec.UseNumber()
		if err := dec.Decode(target); err != nil {
			t.Fatal(err)
		}
	}
	d(raw, &before)
	d(cleaned, &after)
	beforeImport := before[importProvenanceKey].(map[string]any)
	afterImport := after[importProvenanceKey].(map[string]any)
	beforeSources := beforeImport["sources"].(map[string]any)
	afterSources := afterImport["sources"].(map[string]any)
	if !reflect.DeepEqual(beforeSources["current"], afterSources["current"]) {
		t.Fatal("current receipt changed")
	}
	stale := beforeSources["stale"].(map[string]any)
	delete(stale, "snapshot_json")
	metadata := stale["metadata"].(map[string]any)
	delete(metadata, "content")
	delete(metadata, "content_raw")
	delete(metadata, "agent")
	delete(metadata, "source_file")
	delete(metadata, "condenser_version")
	delete(metadata, "superseded_by")
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("unexpected cleanup: %s", cleaned)
	}
	all, err := scrubStaleImportBodies(raw, 9, true)
	if err != nil || strings.Contains(string(all), "CURRENT_RAW") || strings.Contains(string(all), "CURRENT\"") {
		t.Fatalf("invalidated move=%s err=%v", all, err)
	}
	opaque := json.RawMessage(`{"_amux_legacy_import":{"kind":"unrelated","snapshot_json":"OLD"}}`)
	result, err := scrubStaleImportBodies(opaque, 1, true)
	if err != nil || string(result) != string(opaque) {
		t.Fatalf("opaque=%s err=%v", result, err)
	}
}

func TestCopyPlainDescriptionExplicitNullStillConflicts(t *testing.T) {
	record := storage.GatewayMemory{
		ID:           "a36b4afa-be55-4436-8449-a9bb94df2372",
		ProjectIdent: "alpha", ServerRevision: 1, MemoryType: "user", Content: "body",
		Provenance: json.RawMessage(`{"_amux_legacy_import":{"kind":"agent-memory-import-v1","sources":{"one":{"gateway_revision":1,"snapshot_json":"","metadata":{"agent":null}},"two":{"gateway_revision":1,"snapshot_json":"","metadata":{"agent":"person"}}}}}`),
	}
	_, err := copySnapshot(record, nil, "b36b4afa-be55-4436-8449-a9bb94df2372", "beta", time.Now())
	if err == nil || !strings.Contains(err.Error(), "ambiguous source import metadata") {
		t.Fatalf("explicit null should conflict with value: %v", err)
	}
}

func TestEnrichScrubsStaleReceipt(t *testing.T) {
	gateway, before := enrichFixture(t)
	result, err := EnrichCurrent(t.Context(), gateway, "alpha", []string{before.ID}, true)
	if err != nil || result.Items[0].Action != "enriched" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	current, err := CurrentRecord(t.Context(), gateway, "alpha", before.ID)
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]json.RawMessage
	var receipt importProvenance
	if json.Unmarshal(gatewayMemoryProvenance(current.Provenance), &root) != nil || json.Unmarshal(root[importProvenanceKey], &receipt) != nil {
		t.Fatal("receipt missing")
	}
	if receipt.Sources["fixture:"+before.ID].SnapshotJSON != "" {
		t.Fatal("stale snapshot retained")
	}
}

func TestPlainImportedUpdateScrubsKnownOldBodies(t *testing.T) {
	for _, field := range []string{"body", "type", "tags"} {
		t.Run(field, func(t *testing.T) {
			store := searchFixtureStore(t)
			item := importFixture("a36b4afa-be55-4436-8449-a9bb94df2372")
			item.SnapshotJSON, item.SemanticHash, item.SourceRevision = "", "", 0
			content, _ := json.Marshal(item.Content)
			item.SourceMetadata = json.RawMessage(`{"content":` + string(content) + `,"content_raw":"old raw","unknown":{"n":9007199254740993}}`)
			req := ImportCurrentRequest{SourceNamespace: "fixture", SourceSHA256: strings.Repeat("a", 64), Memories: []ImportCurrentItem{item}}
			created, err := ImportCurrent(t.Context(), store, "alpha", req)
			if err != nil || created.Results[0].Action != "created" {
				t.Fatalf("create=%+v %v", created, err)
			}
			gateway := &structuredFixtureTransport{store: store}
			before, err := CurrentRecord(t.Context(), gateway, "alpha", item.LegacyID)
			if err != nil {
				t.Fatal(err)
			}
			noop, err := UpdateCurrent(t.Context(), gateway, "alpha", item.LegacyID, &before.Content, nil, nil)
			if err != nil || noop.Action != "unchanged" {
				t.Fatalf("noop=%+v %v", noop, err)
			}
			staleBase := before.ServerRevision - 1
			competing := "stale candidate"
			conflict, err := Push(t.Context(), store, "alpha", PushSource{}, []PushItem{{GatewayMemoryID: &item.LegacyID, BaseRevision: &staleBase, Content: &competing, Provenance: gatewayMemoryProvenance(before.Provenance)}})
			if err != nil || conflict.Results[0].Action != "conflict" {
				t.Fatalf("conflict=%+v %v", conflict, err)
			}
			unchanged, err := CurrentRecord(t.Context(), gateway, "alpha", item.LegacyID)
			if err != nil || string(gatewayMemoryProvenance(unchanged.Provenance)) != string(gatewayMemoryProvenance(before.Provenance)) {
				t.Fatalf("failed write changed receipt: %v", err)
			}
			body, typ, tags := "new body", "reference", []string{"new"}
			var bp, tp *string
			var gp *[]string
			switch field {
			case "body":
				bp = &body
			case "type":
				tp = &typ
			case "tags":
				gp = &tags
			}
			result, err := UpdateCurrent(t.Context(), gateway, "alpha", item.LegacyID, bp, tp, gp)
			if err != nil || result.Action != "updated" {
				t.Fatalf("update=%+v %v", result, err)
			}
			current, err := CurrentRecord(t.Context(), gateway, "alpha", item.LegacyID)
			if err != nil {
				t.Fatal(err)
			}
			var root map[string]json.RawMessage
			var provenance importProvenance
			var metadata map[string]json.RawMessage
			if json.Unmarshal(gatewayMemoryProvenance(current.Provenance), &root) != nil || json.Unmarshal(root[importProvenanceKey], &provenance) != nil || json.Unmarshal(provenance.Sources["fixture:"+item.LegacyID].Metadata, &metadata) != nil {
				t.Fatal("receipt missing")
			}
			if metadata["content"] != nil || metadata["content_raw"] != nil || !strings.Contains(string(metadata["unknown"]), "9007199254740993") {
				t.Fatalf("metadata=%s", provenance.Sources["fixture:"+item.LegacyID].Metadata)
			}
			retry, err := ImportCurrent(t.Context(), store, "alpha", req)
			if err != nil || retry.Results[0].Action != "conflict" {
				t.Fatalf("retry=%+v %v", retry, err)
			}
		})
	}
}

func TestMovePlainReceiptKeepsUnknownFields(t *testing.T) {
	raw := json.RawMessage(`{"_amux_legacy_import":{"kind":"agent-memory-import-v1","unknown":{"n":9007199254740993},"sources":{"source":{"gateway_revision":1,"snapshot_json":"","metadata":{},"future":{"n":9007199254740993}}}}}`)
	moved, err := movePlainImportProvenance(raw, 2)
	if err != nil || !strings.Contains(string(moved), `"unknown":{"n":9007199254740993}`) || !strings.Contains(string(moved), `"future":{"n":9007199254740993}`) || !strings.Contains(string(moved), `"gateway_revision":2`) {
		t.Fatalf("moved=%s err=%v", moved, err)
	}
}

func TestImportReceiptRewriteKeepsUnknownFields(t *testing.T) {
	raw := json.RawMessage(`{"kind":"agent-memory-import-v1","unknown":{"n":9007199254740993},"sources":{"source":{"gateway_revision":1,"snapshot_json":"","metadata":{},"future":{"n":9007199254740993}}}}`)
	var state importProvenance
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatal(err)
	}
	stamp := state.Sources["source"]
	stamp.Revision = 2
	state.Sources["source"] = stamp
	result, err := marshalImportProvenance(raw, state)
	if err != nil || !strings.Contains(string(result), `"unknown":{"n":9007199254740993}`) || !strings.Contains(string(result), `"future":{"n":9007199254740993}`) || !strings.Contains(string(result), `"gateway_revision":2`) {
		t.Fatalf("result=%s err=%v", result, err)
	}
}

func TestImportMetadataUpgradeScrubsEarlierReceipts(t *testing.T) {
	ctx := t.Context()
	store := searchFixtureStore(t)
	item := importFixture("a36b4afa-be55-4436-8449-a9bb94df2372")
	content, _ := json.Marshal(item.Content)
	item.SourceMetadata = json.RawMessage(`{"content":` + string(content) + `,"content_raw":"old raw","extra":9007199254740993}`)
	plain := item
	plain.SnapshotJSON, plain.SemanticHash, plain.SourceRevision = "", "", 0
	first := ImportCurrentRequest{SourceNamespace: "plain", SourceSHA256: strings.Repeat("a", 64), Memories: []ImportCurrentItem{plain}}
	created, err := ImportCurrent(ctx, store, "alpha", first)
	if err != nil || created.Results[0].Action != "created" {
		t.Fatalf("plain import=%+v err=%v", created, err)
	}
	id, base := *created.Results[0].GatewayID, *created.Results[0].ServerRevision
	// Model an earlier receipt already retained alongside the current plain source.
	if err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		record, found, err := tx.Memory(ctx, "alpha", id)
		if err != nil || !found {
			return fmt.Errorf("record found=%v: %v", found, err)
		}
		var root map[string]json.RawMessage
		var imported importProvenance
		if err := json.Unmarshal(gatewayMemoryProvenance(record.Provenance), &root); err != nil {
			return err
		}
		if err := json.Unmarshal(root[importProvenanceKey], &imported); err != nil {
			return err
		}
		old := imported.Sources["plain:"+id]
		old.SnapshotJSON = item.SnapshotJSON
		old.SemanticHash = item.SemanticHash
		old.SourceRevision = item.SourceRevision
		imported.Sources["older:"+id] = old
		root[importProvenanceKey], err = json.Marshal(imported)
		if err != nil {
			return err
		}
		encoded, err := json.Marshal(root)
		if err != nil {
			return err
		}
		record.Provenance = json.RawMessage(encoded)
		return tx.UpdateMemory(ctx, record)
	}); err != nil {
		t.Fatal(err)
	}
	item.GatewayID, item.BaseRevision = &id, &base
	next := ImportCurrentRequest{SourceNamespace: "structured", SourceSHA256: strings.Repeat("b", 64), Memories: []ImportCurrentItem{item}}
	result, err := ImportCurrent(ctx, store, "alpha", next)
	if err != nil || result.Results[0].Action != "mapped" || *result.Results[0].ServerRevision <= base {
		t.Fatalf("upgrade=%+v err=%v", result, err)
	}
	record, err := CurrentRecord(ctx, &structuredFixtureTransport{store: store}, "alpha", id)
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]json.RawMessage
	var imported importProvenance
	if json.Unmarshal(gatewayMemoryProvenance(record.Provenance), &root) != nil || json.Unmarshal(root[importProvenanceKey], &imported) != nil {
		t.Fatal("receipt missing")
	}
	for _, namespace := range []string{"plain", "older"} {
		stamp := imported.Sources[namespace+":"+id]
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(stamp.Metadata, &fields); err != nil {
			t.Fatal(err)
		}
		if stamp.SnapshotJSON != "" || fields["content"] != nil || fields["content_raw"] != nil || string(fields["extra"]) != "9007199254740993" {
			t.Fatalf("%s old receipt=%+v metadata=%s", namespace, stamp, stamp.Metadata)
		}
	}
	current := imported.Sources["structured:"+id]
	if current.SnapshotJSON != item.SnapshotJSON || !sameAppliedMetadata(current.Metadata, item.SourceMetadata) || current.Revision != record.ServerRevision {
		t.Fatalf("new current receipt=%+v", current)
	}
	if _, err := CurrentOKFDocument(ctx, &structuredFixtureTransport{store: store}, "alpha", id); err != nil {
		t.Fatalf("current snapshot unreadable: %v", err)
	}
}

func TestPlainImportEditMoveDoesNotReviveStaleAnnotations(t *testing.T) {
	for _, field := range []string{"body", "type", "tags"} {
		t.Run(field, func(t *testing.T) {
			ctx := t.Context()
			store := searchFixtureStore(t)
			if err := store.InsertProject(ctx, storage.Project{Ident: "beta", ChannelName: "beta", Kind: "adhoc"}); err != nil {
				t.Fatal(err)
			}
			item := importFixture("a36b4afa-be55-4436-8449-a9bb94df2372")
			item.SnapshotJSON, item.SemanticHash, item.SourceRevision = "", "", 0
			content, _ := json.Marshal(item.Content)
			item.SourceMetadata = json.RawMessage(`{"content":` + string(content) + `,"content_raw":"old raw","agent":"old agent","source_file":"old path","condenser_version":"old condenser","superseded_by":"old target","unknown":{"n":9007199254740993}}`)
			req := ImportCurrentRequest{SourceNamespace: "fixture", SourceSHA256: strings.Repeat("a", 64), Memories: []ImportCurrentItem{item}}
			created, err := ImportCurrent(ctx, store, "alpha", req)
			if err != nil || created.Results[0].Action != "created" {
				t.Fatalf("import=%+v %v", created, err)
			}
			gateway := &structuredFixtureTransport{store: store}
			body, typ, tags := "new body", "reference", []string{"new"}
			var bp, tp *string
			var gp *[]string
			switch field {
			case "body":
				bp = &body
			case "type":
				tp = &typ
			case "tags":
				gp = &tags
			}
			edited, err := UpdateCurrent(ctx, gateway, "alpha", item.LegacyID, bp, tp, gp)
			if err != nil || edited.Action != "updated" {
				t.Fatalf("update=%+v %v", edited, err)
			}
			moved, err := Move(ctx, store, "alpha", MoveRequest{GatewayMemoryID: item.LegacyID, TargetProject: "beta", BaseRevision: *edited.ServerRevision})
			if err != nil || moved.Action != "moved" || moved.ServerRevision != *created.Results[0].ServerRevision {
				t.Fatalf("move and matching clocks=%+v %v", moved, err)
			}
			record, err := CurrentRecord(ctx, gateway, "beta", item.LegacyID)
			if err != nil {
				t.Fatal(err)
			}
			agent, err := currentDescriptiveAgent(record)
			if err != nil || agent != nil {
				t.Fatalf("stale agent=%v err=%v", agent, err)
			}
			hidden, err := importedSuperseded(record)
			if err != nil || hidden {
				t.Fatalf("stale supersession=%v err=%v", hidden, err)
			}
			copied, err := Copy(ctx, store, "beta", CopyRequest{GatewayMemoryID: item.LegacyID, TargetProject: "beta", BaseRevision: record.ServerRevision})
			if err != nil || copied.Count != 1 {
				t.Fatalf("copy=%+v err=%v", copied, err)
			}
			copiedRecord, err := CurrentRecord(ctx, gateway, "beta", copied.Items[0].GatewayMemoryID)
			if err != nil {
				t.Fatal(err)
			}
			var root map[string]json.RawMessage
			if json.Unmarshal(gatewayMemoryProvenance(copiedRecord.Provenance), &root) != nil {
				t.Fatal("copy provenance")
			}
			_, snapshot, ok, err := currentSnapshotFromProvenance(copiedRecord, "beta", root)
			if err != nil || !ok {
				t.Fatalf("copy snapshot=%v %v", ok, err)
			}
			for _, key := range []string{"agent", "source_file", "condenser_version", "content_raw"} {
				if string(snapshot.Fields[key]) != "null" {
					t.Errorf("revived %s=%s", key, snapshot.Fields[key])
				}
			}
			var receipt importProvenance
			if json.Unmarshal(gatewayMemoryProvenance(record.Provenance), &root) != nil || json.Unmarshal(root[importProvenanceKey], &receipt) != nil {
				t.Fatal("receipt missing")
			}
			stamp := receipt.Sources["fixture:"+item.LegacyID]
			var metadata map[string]json.RawMessage
			if json.Unmarshal(stamp.Metadata, &metadata) != nil {
				t.Fatal("metadata")
			}
			if string(metadata["unknown"]) != `{"n":9007199254740993}` || stamp.AccessCount == nil || *stamp.AccessCount != 7 {
				t.Fatalf("receipt=%+v metadata=%s", stamp, stamp.Metadata)
			}
			if err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
				access, found, err := tx.MemoryAccess(ctx, "beta", item.LegacyID)
				if err != nil || !found || access.Count != 7 {
					return fmt.Errorf("access=%+v found=%v err=%v", access, found, err)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			retry, err := ImportCurrent(ctx, store, "alpha", req)
			if err != nil || retry.Results[0].Action != "conflict" {
				t.Fatalf("stale retry=%+v %v", retry, err)
			}
		})
	}
}

func TestPlainMoveCopyIgnoresScrubbedStaleDescription(t *testing.T) {
	ctx := t.Context()
	store := searchFixtureStore(t)
	if err := store.InsertProject(ctx, storage.Project{Ident: "beta", ChannelName: "beta", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	item := importFixture("a36b4afa-be55-4436-8449-a9bb94df2372")
	item.SnapshotJSON, item.SemanticHash, item.SourceRevision = "", "", 0
	item.SourceMetadata = json.RawMessage(`{"agent":"old agent","source_file":"old path"}`)
	req := ImportCurrentRequest{SourceNamespace: "old", SourceSHA256: strings.Repeat("a", 64), Memories: []ImportCurrentItem{item}}
	created, err := ImportCurrent(ctx, store, "alpha", req)
	if err != nil || created.Results[0].Action != "created" {
		t.Fatalf("import=%+v %v", created, err)
	}
	gateway := &structuredFixtureTransport{store: store}
	body := "new body"
	edited, err := UpdateCurrent(ctx, gateway, "alpha", item.LegacyID, &body, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Model a second source verified at the new current revision.
	if err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		record, found, err := tx.Memory(ctx, "alpha", item.LegacyID)
		if err != nil || !found {
			return fmt.Errorf("record found=%v err=%v", found, err)
		}
		var root map[string]json.RawMessage
		var state importProvenance
		if err := json.Unmarshal(gatewayMemoryProvenance(record.Provenance), &root); err != nil {
			return err
		}
		if err := json.Unmarshal(root[importProvenanceKey], &state); err != nil {
			return err
		}
		stamp := state.Sources["old:"+item.LegacyID]
		stamp.Revision = record.ServerRevision
		stamp.Metadata = json.RawMessage(`{"agent":"current agent","source_file":"current path","content_raw":null,"condenser_version":null}`)
		state.Sources["current:"+item.LegacyID] = stamp
		root[importProvenanceKey], err = json.Marshal(state)
		if err != nil {
			return err
		}
		encoded, err := json.Marshal(root)
		if err != nil {
			return err
		}
		record.Provenance = json.RawMessage(encoded)
		return tx.UpdateMemory(ctx, record)
	}); err != nil {
		t.Fatal(err)
	}
	moved, err := Move(ctx, store, "alpha", MoveRequest{GatewayMemoryID: item.LegacyID, TargetProject: "beta", BaseRevision: *edited.ServerRevision})
	if err != nil {
		t.Fatal(err)
	}
	copied, err := Copy(ctx, store, "beta", CopyRequest{GatewayMemoryID: item.LegacyID, TargetProject: "beta", BaseRevision: moved.ServerRevision})
	if err != nil || copied.Count != 1 {
		t.Fatalf("copy=%+v err=%v", copied, err)
	}
	record, err := CurrentRecord(ctx, gateway, "beta", copied.Items[0].GatewayMemoryID)
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]json.RawMessage
	if json.Unmarshal(gatewayMemoryProvenance(record.Provenance), &root) != nil {
		t.Fatal("provenance")
	}
	_, snapshot, ok, err := currentSnapshotFromProvenance(record, "beta", root)
	if err != nil || !ok {
		t.Fatalf("snapshot=%v err=%v", ok, err)
	}
	if string(snapshot.Fields["agent"]) != `"current agent"` || string(snapshot.Fields["source_file"]) != `"current path"` {
		t.Fatalf("wrong description: %s", snapshot.Raw)
	}
}

func sameAppliedMetadata(a, b []byte) bool {
	x, err := decodeImportJSON(a)
	if err != nil {
		return false
	}
	y, err := decodeImportJSON(b)
	return err == nil && reflect.DeepEqual(x, y)
}

func TestImportMetadataEqualityPreservesNumbersAndRejectsTrailingData(t *testing.T) {
	if !sameAppliedMetadata([]byte(`{"n":9007199254740993}`), []byte(`{ "n":9007199254740993 }`)) {
		t.Fatal("same metadata did not match")
	}
	if sameAppliedMetadata([]byte(`{"n":9007199254740993}`), []byte(`{"n":9007199254740992}`)) {
		t.Fatal("large numbers rounded")
	}
	if sameAppliedMetadata([]byte(`{"n":1} {}`), []byte(`{"n":1}`)) {
		t.Fatal("trailing data accepted")
	}
}
