package memory

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nitecon/amux/storage"
)

func TestMovePreservesOpaqueImportProvenance(t *testing.T) {
	raw := json.RawMessage(`{"_amux_legacy_import":{"kind":"application-private","value":9007199254740993}}`)
	record := storage.GatewayMemory{ID: "opaque", ProjectIdent: "alpha", Provenance: raw}
	moved, err := prepareMemoryMove(record, "alpha", "beta", 1)
	if err != nil || string(gatewayMemoryProvenance(moved.Provenance)) != string(raw) {
		t.Fatalf("opaque provenance changed: %+v err=%v", moved.Provenance, err)
	}
	record.Provenance = json.RawMessage(`{"_amux_legacy_import":{"kind":"agent-memory-import-v1"}}`)
	if _, err := prepareMemoryMove(record, "alpha", "beta", 1); err == nil {
		t.Fatal("malformed recognized import metadata accepted")
	}
}

func TestMoveCurrentRecordPreservesStableIDAccessAndRetry(t *testing.T) {
	store := searchFixtureStore(t)
	if err := store.InsertProject(t.Context(), storage.Project{Ident: "beta", ChannelName: "beta", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	content, typ := "durable record", "user"
	created, err := Push(t.Context(), store, "alpha", PushSource{}, []PushItem{{Content: &content, MemoryType: &typ}})
	if err != nil || len(created.Results) != 1 || created.Results[0].GatewayMemoryID == nil || created.Results[0].ServerRevision == nil {
		t.Fatalf("create: %+v %v", created, err)
	}
	id, base := *created.Results[0].GatewayMemoryID, *created.Results[0].ServerRevision
	if err := store.WithGatewayMemoryTx(t.Context(), func(tx *storage.GatewayMemoryTx) error {
		indexed, err := tx.ReplaceMemorySearch(t.Context(), "alpha", storage.GatewayMemorySearchDocument{MemoryID: id, ServerRevision: base, ProjectionVersion: 1, ModelIdentity: "fixture", Dimension: 1, Vector: []byte{1}}, []storage.GatewayMemorySearchSegment{{Ordinal: 0, Searchable: content}})
		if err != nil || !indexed {
			return fmt.Errorf("seed source index: indexed=%v err=%v", indexed, err)
		}
		if err := tx.InitializeMemoryAccess(t.Context(), "alpha", id, true); err != nil {
			return err
		}
		if _, err := tx.IncrementMemoryAccess(t.Context(), "alpha", id); err != nil {
			return err
		}
		if _, err := tx.IncrementMemoryAccess(t.Context(), "alpha", id); err != nil {
			return err
		}
		return tx.SaveLink(t.Context(), "alpha", "client-a", "local-1", id, 1)
	}); err != nil {
		t.Fatal(err)
	}
	moved, err := Move(t.Context(), store, "alpha", MoveRequest{GatewayMemoryID: id, TargetProject: "beta", BaseRevision: base})
	if err != nil || moved.Action != "moved" || moved.GatewayMemoryID != id || moved.SourceRevision != 2 || moved.ServerRevision != 1 {
		t.Fatalf("move: %+v %v", moved, err)
	}
	if _, found := moveTestMemory(t, store, "alpha", id); found {
		t.Fatal("source still contains moved row")
	}
	current, found := moveTestMemory(t, store, "beta", id)
	if !found || current.ID != id || current.ProjectIdent != "beta" || current.Content != content || current.ServerRevision != 1 {
		t.Fatalf("destination row: %+v found=%v", current, found)
	}
	if err := store.WithGatewayMemoryTx(t.Context(), func(tx *storage.GatewayMemoryTx) error {
		access, found, err := tx.MemoryAccess(t.Context(), "beta", id)
		if err != nil || !found || access.Count != 2 || access.BaselineKnown {
			return fmt.Errorf("access after move: %+v found=%v err=%v", access, found, err)
		}
		link, err := tx.LinkedMemoryID(t.Context(), "alpha", "client-a", "local-1")
		if err != nil || link != "" {
			return fmt.Errorf("old client link survived: %q %v", link, err)
		}
		sourceRows, err := tx.SearchCorpus(t.Context(), []string{"alpha"}, "", 10)
		if err != nil || len(sourceRows) != 0 {
			return fmt.Errorf("source search corpus: %d rows %v", len(sourceRows), err)
		}
		targetRows, err := tx.SearchCorpus(t.Context(), []string{"beta"}, "", 10)
		if err != nil || len(targetRows) != 1 || targetRows[0].Record.ID != id || targetRows[0].Document != nil {
			return fmt.Errorf("target search corpus after invalidation: %+v %v", targetRows, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	retry, err := Move(t.Context(), store, "alpha", MoveRequest{GatewayMemoryID: id, TargetProject: "beta", BaseRevision: base})
	if err != nil || retry.Action != "already_moved" || retry.ServerRevision != moved.ServerRevision {
		t.Fatalf("desired-state retry: %+v %v", retry, err)
	}
	if err := store.WithGatewayMemoryTx(t.Context(), func(tx *storage.GatewayMemoryTx) error {
		sourceRevision, err := tx.Revision(t.Context(), "alpha")
		if err != nil || sourceRevision != moved.SourceRevision {
			return fmt.Errorf("retry changed source clock: %d %v", sourceRevision, err)
		}
		targetRevision, err := tx.Revision(t.Context(), "beta")
		if err != nil || targetRevision != moved.ServerRevision {
			return fmt.Errorf("retry changed target clock: %d %v", targetRevision, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestMoveImportedSnapshotPreservesLifecycleAndAliasesMappedSource(t *testing.T) {
	store := searchFixtureStore(t)
	if err := store.InsertProject(t.Context(), storage.Project{Ident: "beta", ChannelName: "beta", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	legacyID := "a36b4afa-be55-4436-8449-a9bb94df2372"
	gatewayID := "b36b4afa-be55-4436-8449-a9bb94df2372"
	item := importFixture(legacyID)
	item.GatewayID = &gatewayID
	item.SnapshotJSON = strings.ReplaceAll(item.SnapshotJSON, `"__global__"`, `"legacy-project"`)
	item.SnapshotJSON = strings.ReplaceAll(item.SnapshotJSON, `"scope":"global"`, `"scope":"project"`)
	item.SnapshotJSON = strings.Replace(item.SnapshotJSON, `"content_raw":null`, `"content_raw":"previous private body"`, 1)
	item.SnapshotJSON = strings.Replace(item.SnapshotJSON, `"superseded_by":null`, `"superseded_by":"replacement"`, 1)
	item.SnapshotJSON = strings.Replace(item.SnapshotJSON, `"verifications":[]`, `"verifications":[{"actor":"reviewer","verified_at":"2026-12-01T00:00:00Z","verification_kind":"manual","metadata":{"score":9007199254740993}}]`, 1)
	sum := sha256.Sum256([]byte(item.SnapshotJSON))
	item.SemanticHash = fmt.Sprintf("%x", sum)
	mappedBase := int64(1)
	item.BaseRevision = &mappedBase
	if err := store.WithGatewayMemoryTx(t.Context(), func(tx *storage.GatewayMemoryTx) error {
		now := gatewayMemoryNow()
		return tx.InsertMemory(t.Context(), storage.GatewayMemory{ID: gatewayID, ProjectIdent: "alpha", ServerRevision: mappedBase, Content: item.Content, MemoryType: item.MemoryType, Tags: item.Tags, ContentHash: memoryHash(item.Content), CreatedAt: now, UpdatedAt: now})
	}); err != nil {
		t.Fatalf("create mapped gateway record: %v", err)
	}
	request := ImportCurrentRequest{SourceNamespace: "fixture", SourceSHA256: strings.Repeat("a", 64), Memories: []ImportCurrentItem{item}}
	created, err := ImportCurrent(t.Context(), store, "alpha", request)
	if err != nil || created.Results[0].Action != "mapped" {
		t.Fatalf("import: %+v %v", created, err)
	}
	base := *created.Results[0].ServerRevision
	beforeRecord, found := moveTestMemory(t, store, "alpha", gatewayID)
	if !found {
		t.Fatal("mapped record missing before move")
	}
	var beforeProvenance map[string]json.RawMessage
	var beforeImport importProvenance
	if json.Unmarshal(gatewayMemoryProvenance(beforeRecord.Provenance), &beforeProvenance) != nil || json.Unmarshal(beforeProvenance[importProvenanceKey], &beforeImport) != nil {
		t.Fatal("source import receipts missing before move")
	}
	first, err := Move(t.Context(), store, "alpha", MoveRequest{GatewayMemoryID: gatewayID, TargetProject: "beta", BaseRevision: base})
	if err != nil || first.Action != "moved" {
		t.Fatalf("first move: %+v %v", first, err)
	}
	transport := &structuredFixtureTransport{store: store}
	current, err := CurrentRecord(t.Context(), transport, "beta", gatewayID)
	if err != nil {
		t.Fatal(err)
	}
	var provenance map[string]json.RawMessage
	if err := json.Unmarshal(gatewayMemoryProvenance(current.Provenance), &provenance); err != nil {
		t.Fatal(err)
	}
	var afterImport importProvenance
	for key, stamp := range beforeImport.Sources {
		stamp.SnapshotJSON = ""
		beforeImport.Sources[key] = stamp
	}
	if err := json.Unmarshal(provenance[importProvenanceKey], &afterImport); err != nil || !reflect.DeepEqual(beforeImport, afterImport) {
		t.Fatalf("source import receipts changed during move: before=%+v after=%+v err=%v", beforeImport, afterImport, err)
	}
	var state currentSnapshot
	if err := json.Unmarshal(provenance[currentSnapshotKey], &state); err != nil {
		t.Fatal(err)
	}
	if state.GatewayID != gatewayID || state.SourceID != legacyID || state.Project != "beta" || state.SemanticRevision != item.SourceRevision+1 {
		t.Fatalf("moved current snapshot state: %+v", state)
	}
	snapshot, err := ParseLegacySnapshot([]byte(state.SnapshotJSON), state.SemanticHash)
	if err != nil {
		t.Fatal(err)
	}
	if string(snapshot.Fields["project"]) != `"beta"` || !strings.Contains(string(snapshot.Fields["superseded_by"]), "replacement") || string(snapshot.Fields["verifications"]) != "[]" || string(snapshot.Fields["content_raw"]) != "null" || strings.Contains(string(gatewayMemoryProvenance(current.Provenance)), "previous private body") {
		t.Fatalf("moved snapshot fields: project=%s superseded=%s verifications=%s", snapshot.Fields["project"], snapshot.Fields["superseded_by"], snapshot.Fields["verifications"])
	}
	var relations []map[string]json.RawMessage
	if err := json.Unmarshal(snapshot.Fields["relationships"], &relations); err != nil || len(relations) != 1 {
		t.Fatalf("moved relationships=%s err=%v", snapshot.Fields["relationships"], err)
	}
	var aliasRef string
	if err := json.Unmarshal(relations[0]["dst_ref"], &aliasRef); err != nil || aliasRef != "memory://project/legacy-project/"+legacyID {
		t.Fatalf("alias ref=%q err=%v", aliasRef, err)
	}
	if superseded, err := importedSuperseded(current); err != nil || !superseded {
		t.Fatalf("moved supersession=%v err=%v", superseded, err)
	}
	if err := validateGatewayMemoryOKF(PushItem{OKF: current.OKF, ConceptHash: current.ConceptHash}); err != nil {
		t.Fatalf("moved OKF document is invalid: %v", err)
	}
	second, err := Move(t.Context(), store, "beta", MoveRequest{GatewayMemoryID: gatewayID, TargetProject: "alpha", BaseRevision: first.ServerRevision})
	if err != nil || second.Action != "moved" || second.ServerRevision != 4 {
		t.Fatalf("second move: %+v %v", second, err)
	}
	current, err = CurrentRecord(t.Context(), transport, "alpha", gatewayID)
	if err != nil {
		t.Fatalf("second move lookup: %v", err)
	}
	aliases := importedSnapshotAliasRefs(t, current)
	if len(aliases) != 2 || aliases[0] != "memory://project/beta/"+legacyID || aliases[1] != "memory://project/legacy-project/"+legacyID {
		t.Fatalf("second move aliases: %v", aliases)
	}
}

func moveTestMemory(t *testing.T, store *storage.Store, project, id string) (storage.GatewayMemory, bool) {
	t.Helper()
	var record storage.GatewayMemory
	var found bool
	if err := store.WithGatewayMemoryTx(t.Context(), func(tx *storage.GatewayMemoryTx) error {
		var err error
		record, found, err = tx.Memory(t.Context(), project, id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return record, found
}

func importedSnapshotAliasCount(t *testing.T, record storage.GatewayMemory) int {
	return len(importedSnapshotAliasRefs(t, record))
}

func importedSnapshotAliasRefs(t *testing.T, record storage.GatewayMemory) []string {
	t.Helper()
	var root map[string]json.RawMessage
	var state currentSnapshot
	if json.Unmarshal(gatewayMemoryProvenance(record.Provenance), &root) != nil || json.Unmarshal(root[currentSnapshotKey], &state) != nil {
		t.Fatal("current snapshot state is missing")
	}
	snapshot, err := ParseLegacySnapshot([]byte(state.SnapshotJSON), state.SemanticHash)
	if err != nil {
		t.Fatal(err)
	}
	var relationships []map[string]json.RawMessage
	if err := json.Unmarshal(snapshot.Fields["relationships"], &relationships); err != nil {
		t.Fatal(err)
	}
	refs := make([]string, 0, len(relationships))
	for _, relationship := range relationships {
		var relation, ref string
		if json.Unmarshal(relationship["relation"], &relation) == nil && relation == "aliases" && json.Unmarshal(relationship["dst_ref"], &ref) == nil {
			refs = append(refs, ref)
		}
	}
	return refs
}

func TestMoveRejectsStaleRevisionAndUnsupportedGlobalType(t *testing.T) {
	store := searchFixtureStore(t)
	if err := store.InsertProject(t.Context(), storage.Project{Ident: "beta", ChannelName: "beta", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	content, typ := "global-only", "preference"
	created, err := Push(t.Context(), store, GlobalScopeIdent, PushSource{}, []PushItem{{Content: &content, MemoryType: &typ}})
	if err != nil || len(created.Results) != 1 || created.Results[0].GatewayMemoryID == nil || created.Results[0].ServerRevision == nil {
		t.Fatalf("create global preference: %+v %v", created, err)
	}
	id, revision := *created.Results[0].GatewayMemoryID, *created.Results[0].ServerRevision
	if _, err := Move(t.Context(), store, GlobalScopeIdent, MoveRequest{GatewayMemoryID: id, TargetProject: "beta", BaseRevision: revision}); err == nil {
		t.Fatal("moved reserved global preference into a project")
	}
	if _, found := moveTestMemory(t, store, GlobalScopeIdent, id); !found {
		t.Fatal("rejected move changed global record")
	}
	plain, plainType := "stale", "user"
	created, err = Push(t.Context(), store, "alpha", PushSource{}, []PushItem{{Content: &plain, MemoryType: &plainType}})
	if err != nil || created.Results[0].GatewayMemoryID == nil {
		t.Fatalf("create stale record: %+v %v", created, err)
	}
	base := *created.Results[0].ServerRevision
	updated := "updated before stale move"
	if _, err := Push(t.Context(), store, "alpha", PushSource{}, []PushItem{{GatewayMemoryID: created.Results[0].GatewayMemoryID, BaseRevision: &base, Content: &updated}}); err != nil {
		t.Fatal(err)
	}
	stale := base
	if _, err := Move(t.Context(), store, "alpha", MoveRequest{GatewayMemoryID: *created.Results[0].GatewayMemoryID, TargetProject: "beta", BaseRevision: stale}); err != ErrRecordConflict {
		t.Fatalf("stale move error=%v, want conflict", err)
	}
}

func TestMoveToGlobalCreatesScopeOnDemand(t *testing.T) {
	store, err := openMemoryFixture(t.Context(), filepath.Join(t.TempDir(), "move-global.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.InsertProject(t.Context(), storage.Project{Ident: "alpha", ChannelName: "alpha", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	content, typ := "durable globalizable lesson", "user"
	created, err := Push(t.Context(), store, "alpha", PushSource{}, []PushItem{{Content: &content, MemoryType: &typ}})
	if err != nil || len(created.Results) != 1 || created.Results[0].GatewayMemoryID == nil || created.Results[0].ServerRevision == nil {
		t.Fatalf("create: %+v %v", created, err)
	}
	id, revision := *created.Results[0].GatewayMemoryID, *created.Results[0].ServerRevision
	moved, err := Move(t.Context(), store, "alpha", MoveRequest{GatewayMemoryID: id, TargetProject: GlobalScopeIdent, BaseRevision: revision})
	if err != nil || moved.Action != "moved" || moved.ProjectIdent != GlobalScopeIdent {
		t.Fatalf("move to fresh global scope: %+v %v", moved, err)
	}
	if record, found := moveTestMemory(t, store, GlobalScopeIdent, id); !found || record.ProjectIdent != GlobalScopeIdent || record.ID != id {
		t.Fatalf("global record: %+v found=%v", record, found)
	}
}

func TestMovePlainImportedSupersessionStaysCurrent(t *testing.T) {
	store := searchFixtureStore(t)
	if err := store.InsertProject(t.Context(), storage.Project{Ident: "beta", ChannelName: "beta", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	item := importFixture("a36b4afa-be55-4436-8449-a9bb94df2372")
	item.SnapshotJSON, item.SemanticHash, item.SourceRevision = "", "", 0
	item.SourceMetadata = json.RawMessage(`{"superseded_by":"replacement","content_raw":"previous private body","large":9007199254740993}`)
	created, err := ImportCurrent(t.Context(), store, "alpha", ImportCurrentRequest{SourceNamespace: "plain", SourceSHA256: strings.Repeat("b", 64), Memories: []ImportCurrentItem{item}})
	if err != nil || created.Results[0].Action != "created" {
		t.Fatalf("plain import: %+v %v", created, err)
	}
	id := *created.Results[0].GatewayID
	moved, err := Move(t.Context(), store, "alpha", MoveRequest{GatewayMemoryID: id, TargetProject: "beta", BaseRevision: *created.Results[0].ServerRevision})
	if err != nil || moved.Action != "moved" {
		t.Fatalf("plain move: %+v %v", moved, err)
	}
	record, found := moveTestMemory(t, store, "beta", id)
	if !found {
		t.Fatal("plain imported record missing after move")
	}
	if superseded, err := importedSuperseded(record); err != nil || !superseded {
		t.Fatalf("plain supersession=%v err=%v", superseded, err)
	}
	var root map[string]json.RawMessage
	var imported importProvenance
	if json.Unmarshal(gatewayMemoryProvenance(record.Provenance), &root) != nil || json.Unmarshal(root[importProvenanceKey], &imported) != nil {
		t.Fatal("plain import provenance is missing")
	}
	stamp := imported.Sources["plain:"+item.LegacyID]
	if stamp.Revision != moved.ServerRevision || string(stamp.Metadata) != `{"large":9007199254740993,"superseded_by":"replacement"}` || stamp.SnapshotJSON != "" || stamp.SemanticHash != "" {
		t.Fatalf("plain source audit changed: %+v", stamp)
	}
}
