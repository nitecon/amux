package memory

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nitecon/amux/storage"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCopyAtomicDistinctAndScopeFence(t *testing.T) {
	ctx := t.Context()
	store := searchFixtureStore(t)
	if err := store.InsertProject(ctx, storage.Project{Ident: "beta", ChannelName: "beta", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	body, typ := "Fixture title: useful explanation with docs/readme.md", "user"
	tags := []string{"one", "two"}
	created, err := Push(ctx, store, "alpha", PushSource{}, []PushItem{{Content: &body, MemoryType: &typ, Tags: &tags}})
	if err != nil {
		t.Fatal(err)
	}
	id := *created.Results[0].GatewayMemoryID
	rev := *created.Results[0].ServerRevision
	if _, err = Copy(ctx, store, "alpha", CopyRequest{GatewayMemoryID: id, TargetProject: "beta", BaseRevision: rev + 1}); !errors.Is(err, ErrRecordConflict) {
		t.Fatalf("stale single: %v", err)
	}
	if _, err = Copy(ctx, store, "alpha", CopyRequest{TargetProject: "beta", BaseRevision: rev + 1}); !errors.Is(err, ErrRecordConflict) {
		t.Fatalf("stale bulk: %v", err)
	}
	copied, err := Copy(ctx, store, "alpha", CopyRequest{GatewayMemoryID: id, TargetProject: "beta", BaseRevision: rev})
	if err != nil {
		t.Fatal(err)
	}
	if len(copied.Items) != 1 || copied.Items[0].GatewayMemoryID == id {
		t.Fatalf("receipt: %+v", copied)
	}
	original, found := moveTestMemory(t, store, "alpha", id)
	if !found || original.ServerRevision != rev || original.Content != body {
		t.Fatalf("source: %+v", original)
	}
	item, found := moveTestMemory(t, store, "beta", copied.Items[0].GatewayMemoryID)
	if !found || item.Content != body || item.ConceptHash == nil || len(item.OKF) == 0 {
		t.Fatalf("copy: %+v", item)
	}
	var root map[string]json.RawMessage
	var state currentSnapshot
	if json.Unmarshal(gatewayMemoryProvenance(item.Provenance), &root) != nil || json.Unmarshal(root[currentSnapshotKey], &state) != nil {
		t.Fatal("missing current snapshot")
	}
	snap, err := ParseLegacySnapshot([]byte(state.SnapshotJSON), state.SemanticHash)
	if err != nil {
		t.Fatal(err)
	}
	if state.SourceID != item.ID || string(snap.Fields["superseded_by"]) != "null" || string(snap.Fields["verifications"]) != "[]" {
		t.Fatalf("snapshot %+v", state)
	}
	if err = store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		access, found, err := tx.MemoryAccess(ctx, "beta", item.ID)
		if err != nil || !found || access.Count != 0 {
			return fmt.Errorf("copy access %+v found=%v err=%v", access, found, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	bulk, err := Copy(ctx, store, "alpha", CopyRequest{TargetProject: "alpha", BaseRevision: rev})
	if err != nil || len(bulk.Items) != 1 || bulk.Items[0].GatewayMemoryID == id {
		t.Fatalf("same scope bulk %+v %v", bulk, err)
	}
}

// Captured from the checksum-verified agent-memory 1.13.11 executable using a
// private copy of the synthetic fixture; identity and timestamp are fixed to
// the values emitted by that run.
func TestCopySnapshotPinnedGolden(t *testing.T) {
	now, err := time.Parse(time.RFC3339Nano, "2026-12-07T17:38:21.790419315+00:00")
	if err != nil {
		t.Fatal(err)
	}
	source := storage.GatewayMemory{ID: "a36b4afa-be55-4436-8449-a9bb94df2372", Content: "Fixture beta", MemoryType: "user"}
	got, err := copySnapshot(source, nil, "0fc2c464-28f8-45e2-bb0c-1384a2b9fd5b", "beta", now)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"body":"Fixture beta","content_raw":null,"tags":null,"project":"beta","agent":null,"source_file":null,"memory_type":"user","superseded_by":null,"condenser_version":null,"okf":{"type":"Agent Memory/user","title":"Fixture beta","description":null,"resource":null,"status":"stable","stale_after":null,"generated_by":null,"generated_at":"2026-12-07T17:38:21.790419315+00:00","extensions":{"x-agent-memory-derived":{"by":"agent-memory/enrich@1","fields":["title"]}},"x-agent-memory":{"id":"0fc2c464-28f8-45e2-bb0c-1384a2b9fd5b","memory_type":"user","project":"beta","scope":"project"}},"sources":[],"verifications":[],"relationships":[{"dst_memory_id":"a36b4afa-be55-4436-8449-a9bb94df2372","dst_ref":"a36b4afa-be55-4436-8449-a9bb94df2372","relation":"derived_from","confidence":"asserted","producer":"agent-memory","ordinal":0,"metadata":{}}]}`
	if string(got.Raw) != want {
		t.Fatalf("snapshot differs from pinned reference:\n%s\nwant:\n%s", got.Raw, want)
	}
}

func TestCopyBulkRollsBackOnForbiddenTargetType(t *testing.T) {
	ctx := t.Context()
	store := searchFixtureStore(t)
	if err := store.InsertProject(ctx, storage.Project{Ident: "beta", ChannelName: "beta", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	body1, body2, normal, reserved := "normal", "preference", "user", "preference"
	_, err := Push(ctx, store, GlobalScopeIdent, PushSource{}, []PushItem{{Content: &body1, MemoryType: &normal}, {Content: &body2, MemoryType: &reserved}})
	if err != nil {
		t.Fatal(err)
	}
	var clock int64
	if err = store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		var e error
		clock, e = tx.Revision(ctx, GlobalScopeIdent)
		return e
	}); err != nil {
		t.Fatal(err)
	}
	_, err = Copy(ctx, store, GlobalScopeIdent, CopyRequest{TargetProject: "beta", BaseRevision: clock})
	if !errors.Is(err, ErrCopyRequest) {
		t.Fatalf("expected invalid scope/type: %v", err)
	}
	if err = store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		rows, e := tx.SearchCorpus(ctx, []string{"beta"}, "", 100)
		if e != nil {
			return e
		}
		rev, e := tx.Revision(ctx, "beta")
		if e != nil {
			return e
		}
		if len(rows) != 0 || rev != 0 {
			return fmt.Errorf("partial result rows=%d revision=%d", len(rows), rev)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCopyImportedSnapshotUsesNewIdentity(t *testing.T) {
	ctx := t.Context()
	store := searchFixtureStore(t)
	if err := store.InsertProject(ctx, storage.Project{Ident: "beta", ChannelName: "beta", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	legacyID := "a36b4afa-be55-4436-8449-a9bb94df2372"
	item := importFixture(legacyID)
	response, err := ImportCurrent(ctx, store, "alpha", ImportCurrentRequest{SourceNamespace: "fixture", SourceSHA256: strings.Repeat("a", 64), Memories: []ImportCurrentItem{item}})
	if err != nil || len(response.Results) != 1 || response.Results[0].GatewayID == nil {
		t.Fatalf("import %+v %v", response, err)
	}
	id, rev := *response.Results[0].GatewayID, *response.Results[0].ServerRevision
	source, _ := moveTestMemory(t, store, "alpha", id)
	result, err := Copy(ctx, store, "alpha", CopyRequest{GatewayMemoryID: id, TargetProject: "beta", BaseRevision: rev})
	if err != nil {
		t.Fatal(err)
	}
	target, found := moveTestMemory(t, store, "beta", result.Items[0].GatewayMemoryID)
	if !found {
		t.Fatal("missing copy")
	}
	var roots map[string]json.RawMessage
	if err = json.Unmarshal(gatewayMemoryProvenance(target.Provenance), &roots); err != nil {
		t.Fatal(err)
	}
	if _, found := roots[importProvenanceKey]; found {
		t.Fatal("copy retained original import identity")
	}
	var current currentSnapshot
	if json.Unmarshal(roots[currentSnapshotKey], &current) != nil || current.SourceID != target.ID || current.GatewayID != target.ID || current.Project != "beta" {
		t.Fatalf("copy state %+v", current)
	}
	unchanged, _ := moveTestMemory(t, store, "alpha", id)
	if string(gatewayMemoryProvenance(source.Provenance)) != string(gatewayMemoryProvenance(unchanged.Provenance)) || string(source.OKF) != string(unchanged.OKF) {
		t.Fatal("source metadata changed")
	}
}

func TestCopyBulkAcrossPagesSameScope(t *testing.T) {
	ctx := t.Context()
	store := searchFixtureStore(t)
	err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		for i := 1; i <= 257; i++ {
			id := fmt.Sprintf("00000000-0000-4000-8000-%012d", i)
			body := fmt.Sprintf("page fixture %d", i)
			if e := tx.InsertMemory(ctx, storage.GatewayMemory{ID: id, ProjectIdent: "alpha", ServerRevision: int64(i), Content: body, ContentHash: memoryHash(body), MemoryType: "user", Tags: []string{}, CreatedAt: 1, UpdatedAt: 1}); e != nil {
				return e
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := Copy(ctx, store, "alpha", CopyRequest{TargetProject: "alpha", BaseRevision: 257})
	if err != nil || len(result.Items) != 257 {
		t.Fatalf("same scope copy: %d %v", len(result.Items), err)
	}
	if err = store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		var count int
		after := ""
		for {
			rows, e := tx.SearchCorpus(ctx, []string{"alpha"}, after, 256)
			if e != nil {
				return e
			}
			if len(rows) == 0 {
				break
			}
			count += len(rows)
			after = rows[len(rows)-1].Record.ID
		}
		clock, e := tx.Revision(ctx, "alpha")
		if e != nil {
			return e
		}
		if count != 514 || clock != 514 {
			return fmt.Errorf("count=%d clock=%d", count, clock)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCopyPreservesOpaqueProvenanceAcrossCopies(t *testing.T) {
	for _, raw := range []string{`"text"`, `[1,{"n":9007199254740993}]`, `{"_amux_memory_current":{"kind":"custom","n":9007199254740993}}`} {
		t.Run(raw, func(t *testing.T) {
			source := storage.GatewayMemory{ID: "a36b4afa-be55-4436-8449-a9bb94df2372", ProjectIdent: "alpha", Content: "fixture", ContentHash: memoryHash("fixture"), MemoryType: "user", Provenance: json.RawMessage(raw)}
			first, err := prepareMemoryCopy(source, "beta", 1, "b36b4afa-be55-4436-8449-a9bb94df2372")
			if err != nil {
				t.Fatal(err)
			}
			var root map[string]json.RawMessage
			if err = json.Unmarshal(gatewayMemoryProvenance(first.Provenance), &root); err != nil {
				t.Fatal(err)
			}
			if string(root["_amux_copy_source_provenance"]) != raw {
				t.Fatalf("source not preserved: %s", gatewayMemoryProvenance(first.Provenance))
			}
			second, err := prepareMemoryCopy(first, "beta", 2, "c36b4afa-be55-4436-8449-a9bb94df2372")
			if err != nil {
				t.Fatal(err)
			}
			if err = json.Unmarshal(gatewayMemoryProvenance(second.Provenance), &root); err != nil {
				t.Fatal(err)
			}
			if string(root["_amux_copy_source_provenance"]) != raw {
				t.Fatalf("nested or changed: %s", gatewayMemoryProvenance(second.Provenance))
			}
		})
	}
}

func TestCopyGlobalCreationRollsBackOnLaterInvalidType(t *testing.T) {
	ctx := t.Context()
	store, err := openMemoryFixture(ctx, filepath.Join(t.TempDir(), "copy.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.InsertProject(ctx, storage.Project{Ident: "alpha", ChannelName: "alpha", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	if err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		for i, typ := range []string{"user", "custom"} {
			body := fmt.Sprintf("global rollback %d", i)
			id := fmt.Sprintf("00000000-0000-4000-8000-%012d", i+1)
			if err := tx.InsertMemory(ctx, storage.GatewayMemory{ID: id, ProjectIdent: "alpha", ServerRevision: int64(i + 1), Content: body, ContentHash: memoryHash(body), MemoryType: typ, CreatedAt: 1, UpdatedAt: 1}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := Copy(ctx, store, "alpha", CopyRequest{TargetProject: GlobalScopeIdent, BaseRevision: 2}); !errors.Is(err, ErrCopyRequest) {
		t.Fatalf("copy: %v", err)
	}
	if err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		exists, err := tx.ProjectExists(ctx, GlobalScopeIdent)
		if err != nil {
			return err
		}
		if exists {
			return fmt.Errorf("global scope created despite rollback")
		}
		rows, err := tx.SearchCorpus(ctx, []string{GlobalScopeIdent}, "", 10)
		if err != nil {
			return err
		}
		clock, err := tx.Revision(ctx, GlobalScopeIdent)
		if err != nil {
			return err
		}
		if len(rows) != 0 || clock != 0 {
			return fmt.Errorf("partial global copy rows=%d clock=%d", len(rows), clock)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCopyDryRunValidatesWithoutCreatingGlobalScope(t *testing.T) {
	ctx := t.Context()
	store, err := openMemoryFixture(ctx, filepath.Join(t.TempDir(), "preview.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err = store.InsertProject(ctx, storage.Project{Ident: "alpha", ChannelName: "alpha", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	body, typ := "preview copy", "user"
	created, err := Push(ctx, store, "alpha", PushSource{}, []PushItem{{Content: &body, MemoryType: &typ}})
	if err != nil {
		t.Fatal(err)
	}
	id, rev := *created.Results[0].GatewayMemoryID, *created.Results[0].ServerRevision
	result, err := Copy(ctx, store, "alpha", CopyRequest{TargetProject: GlobalScopeIdent, BaseRevision: rev, DryRun: true})
	if err != nil || !result.DryRun || len(result.Items) != 1 || result.Items[0].SourceID != id || result.Items[0].GatewayMemoryID != "" || result.Items[0].ServerRevision != 0 {
		t.Fatalf("preview %+v %v", result, err)
	}
	if err = store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		exists, e := tx.ProjectExists(ctx, GlobalScopeIdent)
		if e != nil {
			return e
		}
		if exists {
			return fmt.Errorf("preview created global scope")
		}
		clock, e := tx.Revision(ctx, "alpha")
		if e != nil {
			return e
		}
		if clock != rev {
			return fmt.Errorf("source clock changed")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCopyPlainImportAfterNativeUpdate(t *testing.T) {
	ctx := t.Context()
	store := searchFixtureStore(t)
	if err := store.InsertProject(ctx, storage.Project{Ident: "beta", ChannelName: "beta", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	item := importFixture("a36b4afa-be55-4436-8449-a9bb94df2372")
	item.SnapshotJSON = ""
	item.SemanticHash = ""
	item.SourceRevision = 0
	item.SourceMetadata = json.RawMessage(`{"agent":"legacy-agent","source_file":"prior.md","content_raw":"old raw","condenser_version":"v1","superseded_by":null}`)
	response, err := ImportCurrent(ctx, store, "alpha", ImportCurrentRequest{SourceNamespace: "fixture", SourceSHA256: strings.Repeat("a", 64), Memories: []ImportCurrentItem{item}})
	if err != nil || response.Results[0].GatewayID == nil {
		t.Fatalf("import %+v %v", response, err)
	}
	id := *response.Results[0].GatewayID
	original, _ := moveTestMemory(t, store, "alpha", id)
	firstCopy, err := Copy(ctx, store, "alpha", CopyRequest{GatewayMemoryID: id, TargetProject: "beta", BaseRevision: original.ServerRevision})
	if err != nil {
		t.Fatal(err)
	}
	firstRecord, found := moveTestMemory(t, store, "beta", firstCopy.Items[0].GatewayMemoryID)
	if !found || strings.Contains(string(gatewayMemoryProvenance(firstRecord.Provenance)), "old raw") {
		t.Fatalf("copied prior raw body in provenance: %+v", firstRecord)
	}
	transport := &structuredFixtureTransport{store: store}
	newBody := "current updated body"
	result, err := UpdateCurrent(ctx, transport, "alpha", id, &newBody, nil, nil)
	if err != nil || result.ServerRevision == nil {
		t.Fatalf("update %+v %v", result, err)
	}
	copied, err := Copy(ctx, store, "alpha", CopyRequest{GatewayMemoryID: id, TargetProject: "beta", BaseRevision: *result.ServerRevision})
	if err != nil {
		t.Fatal(err)
	}
	record, found := moveTestMemory(t, store, "beta", copied.Items[0].GatewayMemoryID)
	if !found || record.Content != newBody {
		t.Fatalf("copy %+v", record)
	}
	var root map[string]json.RawMessage
	var current currentSnapshot
	if json.Unmarshal(gatewayMemoryProvenance(record.Provenance), &root) != nil || json.Unmarshal(root[currentSnapshotKey], &current) != nil {
		t.Fatal("missing current snapshot")
	}
	snapshot, err := ParseLegacySnapshot([]byte(current.SnapshotJSON), current.SemanticHash)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"agent", "source_file", "content_raw", "condenser_version"} {
		if string(snapshot.Fields[field]) != "null" {
			t.Fatalf("stale %s copied: %s", field, snapshot.Fields[field])
		}
	}
}

func TestCopySnapshotDropsRetainedRawBody(t *testing.T) {
	raw := strings.Replace(pinnedLegacySnapshot, `"content_raw":null`, `"content_raw":"old raw body"`, 1)
	source := storage.GatewayMemory{ID: "a36b4afa-be55-4436-8449-a9bb94df2372", Content: "Fixture beta", MemoryType: "user"}
	snapshot := legacySnapshotFixture(t, raw)
	copied, err := copySnapshot(source, snapshot, "0fc2c464-28f8-45e2-bb0c-1384a2b9fd5b", "beta", time.Now())
	if err != nil || string(copied.Fields["content_raw"]) != "null" || strings.Contains(string(copied.Raw), "old raw body") {
		t.Fatalf("copy retained prior body: %+v err=%v", copied, err)
	}
}

func TestCopyAndBootstrapIgnoreRawOnlySourceDifferences(t *testing.T) {
	stamps := importProvenance{Kind: "agent-memory-import-v1", Sources: map[string]importStamp{
		"one": {Revision: 1, Metadata: json.RawMessage(`{"agent":"same","content_raw":"old one"}`)},
		"two": {Revision: 1, Metadata: json.RawMessage(`{"agent":"same","content_raw":"old two"}`)},
	}}
	raw, err := json.Marshal(map[string]any{importProvenanceKey: stamps})
	if err != nil {
		t.Fatal(err)
	}
	source := storage.GatewayMemory{ID: "a36b4afa-be55-4436-8449-a9bb94df2372", ProjectIdent: "alpha", ServerRevision: 1, Content: "current", MemoryType: "user", Provenance: json.RawMessage(raw)}
	copied, err := copySnapshot(source, nil, "0fc2c464-28f8-45e2-bb0c-1384a2b9fd5b", "beta", time.Now())
	if err != nil || string(copied.Fields["content_raw"]) != "null" || string(copied.Fields["agent"]) != `"same"` {
		t.Fatalf("copy=%+v err=%v", copied, err)
	}
	boot, err := initialOKFSnapshot(source, "alpha", nil, false)
	if err != nil || string(boot.Fields["content_raw"]) != "null" || string(boot.Fields["agent"]) != `"same"` {
		t.Fatalf("bootstrap=%+v err=%v", boot, err)
	}
}
