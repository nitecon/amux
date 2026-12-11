package memory

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/nitecon/amux/storage"
)

type structuredFixtureTransport struct {
	store      *storage.Store
	writes     int
	beforePush func()
}

func (g *structuredFixtureTransport) PullMemories(ctx context.Context, project string, request PullRequest) (*PullResponse, error) {
	return Pull(ctx, g.store, project, request)
}
func (g *structuredFixtureTransport) PushMemoriesWithSource(ctx context.Context, project string, source PushSource, items []PushItem) (*PushResponse, error) {
	g.writes++
	if g.beforePush != nil {
		f := g.beforePush
		g.beforePush = nil
		f()
	}
	return Push(ctx, g.store, project, source, items)
}

func structuredFixture(t *testing.T) (*structuredFixtureTransport, ImportCurrentRequest, storage.GatewayMemory) {
	t.Helper()
	store := searchFixtureStore(t)
	item := importFixture("a36b4afa-be55-4436-8449-a9bb94df2372")
	req := ImportCurrentRequest{SourceNamespace: "fixture", SourceSHA256: strings.Repeat("a", 64), Memories: []ImportCurrentItem{item}}
	result, err := ImportCurrent(t.Context(), store, "alpha", req)
	if err != nil || result.Results[0].Action != "created" {
		t.Fatalf("import=%+v %v", result, err)
	}
	gateway := &structuredFixtureTransport{store: store}
	record, err := CurrentRecord(t.Context(), gateway, "alpha", item.LegacyID)
	if err != nil {
		t.Fatal(err)
	}
	return gateway, req, record
}

func TestStructuredUpdateBootstrapsThenRetainsCurrentSnapshot(t *testing.T) {
	gateway, req, before := structuredFixture(t)
	beforeRaw := gatewayMemoryProvenance(before.Provenance)
	var oldRoot map[string]json.RawMessage
	if err := json.Unmarshal(beforeRaw, &oldRoot); err != nil {
		t.Fatal(err)
	}
	content := "updated body"
	result, err := UpdateCurrent(t.Context(), gateway, "alpha", before.ID, &content, nil, nil)
	if err != nil || result.Action != "updated" || gateway.writes != 1 {
		t.Fatalf("update=%+v %v writes=%d", result, err, gateway.writes)
	}
	updated, err := CurrentRecord(t.Context(), gateway, "alpha", before.ID)
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal(gatewayMemoryProvenance(updated.Provenance), &root); err != nil {
		t.Fatal(err)
	}
	expected, err := scrubStaleImportBodies(beforeRaw, updated.ServerRevision, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(expected, &oldRoot); err != nil {
		t.Fatal(err)
	}
	if !sameAppliedMetadata(oldRoot[importProvenanceKey], root[importProvenanceKey]) {
		t.Fatal("import receipt changed beyond stale body cleanup")
	}
	var current currentSnapshot
	if err := json.Unmarshal(root[currentSnapshotKey], &current); err != nil {
		t.Fatal(err)
	}
	if current.SemanticRevision != req.Memories[0].SourceRevision+1 || current.SourceID != before.ID {
		t.Fatalf("current marker=%+v", current)
	}
	if _, err := verifiedCurrentSnapshot(updated, "alpha", current); err != nil {
		t.Fatal(err)
	}
	newTags := []string{"one", "two"}
	result, err = UpdateCurrent(t.Context(), gateway, "alpha", before.ID, nil, nil, &newTags)
	if err != nil || result.Action != "updated" {
		t.Fatalf("second update=%+v %v", result, err)
	}
	after, err := CurrentRecord(t.Context(), gateway, "alpha", before.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Content != content || !reflect.DeepEqual(after.Tags, newTags) {
		t.Fatalf("current=%+v", after)
	}
	if err := json.Unmarshal(gatewayMemoryProvenance(after.Provenance), &root); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(root[currentSnapshotKey], &current); err != nil || current.SemanticRevision != req.Memories[0].SourceRevision+2 {
		t.Fatalf("second state=%+v %v", current, err)
	}
	if _, err := verifiedCurrentSnapshot(after, "alpha", current); err != nil {
		t.Fatal(err)
	}
	if imported, err := ImportCurrent(t.Context(), gateway.store, "alpha", req); err != nil || imported.Results[0].Action != "conflict" {
		t.Fatalf("stale reimport=%+v %v", imported, err)
	}
}

func TestStructuredUpdateNoopAndCASConflict(t *testing.T) {
	gateway, _, record := structuredFixture(t)
	result, err := UpdateCurrent(t.Context(), gateway, "alpha", record.ID, &record.Content, nil, nil)
	if err != nil || result.Action != "unchanged" || gateway.writes != 0 {
		t.Fatalf("noop=%+v %v writes=%d", result, err, gateway.writes)
	}
	competitor := "concurrent change"
	gateway.beforePush = func() {
		rev := record.ServerRevision
		response, err := Push(t.Context(), gateway.store, "alpha", PushSource{}, []PushItem{{GatewayMemoryID: &record.ID, BaseRevision: &rev, Content: &competitor}})
		if err != nil || response.Results[0].Action != "updated" {
			t.Fatalf("competing update=%+v %v", response, err)
		}
	}
	content := "stale edit"
	result, err = UpdateCurrent(t.Context(), gateway, "alpha", record.ID, &content, nil, nil)
	if !errors.Is(err, ErrRecordConflict) || result.Action != "conflict" || gateway.writes != 1 {
		t.Fatalf("conflict=%+v %v writes=%d", result, err, gateway.writes)
	}
	after, err := CurrentRecord(t.Context(), gateway, "alpha", record.ID)
	if err != nil || after.Content != competitor {
		t.Fatalf("concurrent content=%+v %v", after, err)
	}
}

func TestStructuredUpdateRebuildsCorruptCurrentState(t *testing.T) {
	gateway, _, record := structuredFixture(t)
	if err := gateway.store.WithGatewayMemoryTx(t.Context(), func(tx *storage.GatewayMemoryTx) error {
		var root map[string]json.RawMessage
		if err := json.Unmarshal(gatewayMemoryProvenance(record.Provenance), &root); err != nil {
			return err
		}
		root[currentSnapshotKey] = json.RawMessage(`{"kind":"legacy-snapshot-v1","gateway_id":"wrong"}`)
		raw, err := json.Marshal(root)
		if err != nil {
			return err
		}
		record.Provenance = json.RawMessage(raw)
		return tx.UpdateMemory(t.Context(), record)
	}); err != nil {
		t.Fatal(err)
	}
	assertRebuiltUpdate(t, gateway, record, "replacement content")
}

func TestStructuredUpdateExplicitEmptyTagsIsSemanticChange(t *testing.T) {
	gateway, _, record := structuredFixture(t)
	empty := []string{}
	result, err := UpdateCurrent(t.Context(), gateway, "alpha", record.ID, nil, nil, &empty)
	if err != nil || result.Action != "updated" || gateway.writes != 1 {
		t.Fatalf("explicit empty tags=%+v %v writes=%d", result, err, gateway.writes)
	}
	after, err := CurrentRecord(t.Context(), gateway, "alpha", record.ID)
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]json.RawMessage
	var current currentSnapshot
	if json.Unmarshal(gatewayMemoryProvenance(after.Provenance), &root) != nil || json.Unmarshal(root[currentSnapshotKey], &current) != nil {
		t.Fatal("missing current snapshot")
	}
	snapshot, err := ParseLegacySnapshot([]byte(current.SnapshotJSON), current.SemanticHash)
	if err != nil {
		t.Fatal(err)
	}
	if string(snapshot.Fields["tags"]) != "[]" {
		t.Fatalf("expected explicit empty tags, got %s", snapshot.Fields["tags"])
	}
	result, err = UpdateCurrent(t.Context(), gateway, "alpha", record.ID, nil, nil, &empty)
	if err != nil || result.Action != "unchanged" || gateway.writes != 1 {
		t.Fatalf("repeat empty tags=%+v %v writes=%d", result, err, gateway.writes)
	}
}

func TestStructuredUpdateRebuildsSnapshotContentDivergence(t *testing.T) {
	gateway, _, record := structuredFixture(t)
	if err := gateway.store.WithGatewayMemoryTx(t.Context(), func(tx *storage.GatewayMemoryTx) error {
		record.Content = "inconsistent"
		record.ContentHash = memoryHash(record.Content)
		return tx.UpdateMemory(t.Context(), record)
	}); err != nil {
		t.Fatal(err)
	}
	assertRebuiltUpdate(t, gateway, record, "replacement content")
}

// assertRebuiltUpdate checks that a record whose stored snapshot cannot be
// trusted is updated once and left with a snapshot matching its stored fields.
func assertRebuiltUpdate(t *testing.T, gateway *structuredFixtureTransport, before storage.GatewayMemory, content string) {
	t.Helper()
	result, err := UpdateCurrent(t.Context(), gateway, "alpha", before.ID, &content, nil, nil)
	if err != nil || result.Action != "updated" || gateway.writes != 1 {
		t.Fatalf("update=%+v %v writes=%d", result, err, gateway.writes)
	}
	after, err := CurrentRecord(t.Context(), gateway, "alpha", before.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Content != content || after.MemoryType != before.MemoryType || !reflect.DeepEqual(after.Tags, before.Tags) || after.CreatedAt != before.CreatedAt || after.ServerRevision != before.ServerRevision+1 {
		t.Fatalf("after=%+v before=%+v", after, before)
	}
	var root map[string]json.RawMessage
	var current currentSnapshot
	if json.Unmarshal(gatewayMemoryProvenance(after.Provenance), &root) != nil || json.Unmarshal(root[currentSnapshotKey], &current) != nil {
		t.Fatal("missing current snapshot")
	}
	if _, err := verifiedCurrentSnapshot(after, "alpha", current); err != nil {
		t.Fatal(err)
	}
	if _, found := root[importProvenanceKey]; !found {
		t.Fatal("import provenance was dropped")
	}
}

func TestStructuredUpdatePreservesSourceAndClientTimes(t *testing.T) {
	gateway, _, record := structuredFixture(t)
	agent, host, client, version := "fixture-agent", "fixture-host", "fixture-client", "1"
	created, updated := int64(123), int64(456)
	if err := gateway.store.WithGatewayMemoryTx(t.Context(), func(tx *storage.GatewayMemoryTx) error {
		record.SourceAgentID = &agent
		record.SourceHostname = &host
		record.SourceClient = &client
		record.SourceClientVersion = &version
		record.ClientCreatedAt = &created
		record.ClientUpdatedAt = &updated
		return tx.UpdateMemory(t.Context(), record)
	}); err != nil {
		t.Fatal(err)
	}
	content := "preserved metadata update"
	if _, err := UpdateCurrent(t.Context(), gateway, "alpha", record.ID, &content, nil, nil); err != nil {
		t.Fatal(err)
	}
	after, err := CurrentRecord(t.Context(), gateway, "alpha", record.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(recordPushSource(after), recordPushSource(record)) || !reflect.DeepEqual(after.ClientCreatedAt, record.ClientCreatedAt) || !reflect.DeepEqual(after.ClientUpdatedAt, record.ClientUpdatedAt) {
		t.Fatalf("source metadata changed: %+v", after)
	}
}

func TestStructuredUpdateTypePreservesSourceSpellingAndGatewayNormalization(t *testing.T) {
	gateway, _, record := structuredFixture(t)
	typ := "  Reference  "
	result, err := UpdateCurrent(t.Context(), gateway, "alpha", record.ID, nil, &typ, nil)
	if err != nil || result.Action != "updated" {
		t.Fatalf("type update=%+v %v", result, err)
	}
	after, err := CurrentRecord(t.Context(), gateway, "alpha", record.ID)
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]json.RawMessage
	var current currentSnapshot
	if json.Unmarshal(gatewayMemoryProvenance(after.Provenance), &root) != nil || json.Unmarshal(root[currentSnapshotKey], &current) != nil {
		t.Fatal("missing current marker")
	}
	snapshot, err := verifiedCurrentSnapshot(after, "alpha", current)
	if err != nil {
		t.Fatal(err)
	}
	var sourceType string
	if err := json.Unmarshal(snapshot.Fields["memory_type"], &sourceType); err != nil || sourceType != "Reference" || after.MemoryType != "reference" {
		t.Fatalf("source type=%q gateway type=%q err=%v", sourceType, after.MemoryType, err)
	}
}

func TestStructuredUpdateWithUnchangedFieldsClearsSupersession(t *testing.T) {
	store := searchFixtureStore(t)
	item := importFixture("a36b4afa-be55-4436-8449-a9bb94df2372")
	item.SnapshotJSON = strings.Replace(item.SnapshotJSON, `"superseded_by":null`, `"superseded_by":"old-target"`, 1)
	sum := sha256.Sum256([]byte(item.SnapshotJSON))
	item.SemanticHash = fmt.Sprintf("%x", sum)
	req := ImportCurrentRequest{SourceNamespace: "fixture", SourceSHA256: strings.Repeat("a", 64), Memories: []ImportCurrentItem{item}}
	if response, err := ImportCurrent(t.Context(), store, "alpha", req); err != nil || response.Results[0].Action != "created" {
		t.Fatalf("import=%+v %v", response, err)
	}
	gateway := &structuredFixtureTransport{store: store}
	result, err := UpdateCurrent(t.Context(), gateway, "alpha", item.LegacyID, &item.Content, nil, nil)
	if err != nil || result.Action != "updated" || gateway.writes != 1 {
		t.Fatalf("update=%+v %v writes=%d", result, err, gateway.writes)
	}
	after, err := CurrentRecord(t.Context(), gateway, "alpha", item.LegacyID)
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]json.RawMessage
	var current currentSnapshot
	if json.Unmarshal(gatewayMemoryProvenance(after.Provenance), &root) != nil || json.Unmarshal(root[currentSnapshotKey], &current) != nil {
		t.Fatal("missing current snapshot")
	}
	snapshot, err := verifiedCurrentSnapshot(after, "alpha", current)
	if err != nil {
		t.Fatal(err)
	}
	if string(snapshot.Fields["superseded_by"]) != "null" {
		t.Fatalf("superseded_by=%s", snapshot.Fields["superseded_by"])
	}
}

func TestStructuredUpdateRejectsOversizedProvenanceBeforeWrite(t *testing.T) {
	gateway, _, record := structuredFixture(t)
	if err := gateway.store.WithGatewayMemoryTx(t.Context(), func(tx *storage.GatewayMemoryTx) error {
		var root map[string]json.RawMessage
		if err := json.Unmarshal(gatewayMemoryProvenance(record.Provenance), &root); err != nil {
			return err
		}
		large, err := json.Marshal(strings.Repeat("x", OKFMaxEnvelopeBytes))
		if err != nil {
			return err
		}
		root["additional"] = large
		raw, err := json.Marshal(root)
		if err != nil {
			return err
		}
		record.Provenance = json.RawMessage(raw)
		return tx.UpdateMemory(t.Context(), record)
	}); err != nil {
		t.Fatal(err)
	}
	content := "must not write"
	if _, err := UpdateCurrent(t.Context(), gateway, "alpha", record.ID, &content, nil, nil); err == nil || gateway.writes != 0 {
		t.Fatalf("oversize error=%v writes=%d", err, gateway.writes)
	}
}
