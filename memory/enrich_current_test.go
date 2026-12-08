package memory

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nitecon/amux/storage"
)

func enrichFixture(t *testing.T) (*structuredFixtureTransport, storage.GatewayMemory) {
	t.Helper()
	store := searchFixtureStore(t)
	item := importFixture("a36b4afa-be55-4436-8449-a9bb94df2372")
	item.Content = "Headline: A useful statement\nSee https://example.test/docs"
	body, _ := json.Marshal(item.Content)
	raw := strings.Replace(item.SnapshotJSON, "\"body\":\"<>&\u2028\"", "\"body\":"+string(body), 1)
	raw = strings.Replace(raw, `"title":"Fixture beta"`, `"title":"Authored title"`, 1)
	raw = strings.Replace(raw, `"content_raw":null`, `"content_raw":"previous private body"`, 1)
	raw = strings.Replace(raw, `"extensions":{`, `"extensions":{"custom":{"n":9007199254740993},`, 1)
	raw = strings.Replace(raw, `"verifications":[]`, `"verifications":[{"actor":"reviewer","verified_at":"2026-01-01T00:00:00Z","verification_kind":null,"metadata":{"n":9007199254740993}}]`, 1)
	item.SnapshotJSON = raw
	sum := sha256.Sum256([]byte(raw))
	item.SemanticHash = fmt.Sprintf("%x", sum)
	response, err := ImportCurrent(t.Context(), store, "alpha", ImportCurrentRequest{SourceNamespace: "fixture", SourceSHA256: strings.Repeat("a", 64), Memories: []ImportCurrentItem{item}})
	if err != nil || response.Results[0].Action != "created" {
		t.Fatalf("import %+v %v", response, err)
	}
	gateway := &structuredFixtureTransport{store: store}
	record, err := CurrentRecord(t.Context(), gateway, "alpha", item.LegacyID)
	if err != nil {
		t.Fatal(err)
	}
	return gateway, record
}

func TestEnrichCurrentPreviewApplyAndPreserve(t *testing.T) {
	ctx := t.Context()
	gateway, before := enrichFixture(t)
	preview, err := EnrichCurrent(ctx, gateway, "alpha", []string{before.ID}, false)
	if err != nil || len(preview.Items) != 1 || preview.Items[0].Action != "would_enrich" || gateway.writes != 0 {
		t.Fatalf("preview %+v %v", preview, err)
	}
	current, err := CurrentRecord(ctx, gateway, "alpha", before.ID)
	if err != nil || current.ServerRevision != before.ServerRevision {
		t.Fatalf("preview wrote %+v %v", current, err)
	}
	applied, err := EnrichCurrent(ctx, gateway, "alpha", []string{before.ID}, true)
	if err != nil || applied.Items[0].Action != "enriched" || gateway.writes != 1 {
		t.Fatalf("apply %+v %v", applied, err)
	}
	current, err = CurrentRecord(ctx, gateway, "alpha", before.ID)
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]json.RawMessage
	if err = json.Unmarshal(gatewayMemoryProvenance(current.Provenance), &root); err != nil {
		t.Fatal(err)
	}
	state, snapshot, handled, err := currentSnapshotFromProvenance(current, "alpha", root)
	if err != nil || !handled {
		t.Fatalf("snapshot %+v %v", state, err)
	}
	if string(snapshot.Fields["content_raw"]) != "null" || strings.Contains(string(gatewayMemoryProvenance(current.Provenance)), "previous private body") {
		t.Fatal("enrichment retained previous body")
	}
	var okf map[string]json.RawMessage
	json.Unmarshal(snapshot.Fields["okf"], &okf)
	if string(okf["title"]) != `"Authored title"` || !strings.Contains(string(okf["description"]), "useful statement") || !strings.Contains(string(okf["extensions"]), "9007199254740993") || !strings.Contains(string(snapshot.Fields["sources"]), "https://example.test/docs") || !strings.Contains(string(snapshot.Fields["verifications"]), "reviewer") || !strings.Contains(string(snapshot.Fields["verifications"]), "9007199254740993") {
		t.Fatalf("metadata lost: %s", snapshot.Raw)
	}
	again, err := EnrichCurrent(ctx, gateway, "alpha", []string{before.ID}, true)
	if err != nil || again.Items[0].Action != "unchanged" || gateway.writes != 1 {
		t.Fatalf("idempotence %+v %v", again, err)
	}
}

func TestEnrichSnapshotClearsRawWithoutDerivedChanges(t *testing.T) {
	raw := strings.Replace(pinnedLegacySnapshot, `"content_raw":null`, `"content_raw":"old body"`, 1)
	snapshot := legacySnapshotFixture(t, raw)
	updated, fields, err := enrichSnapshot(snapshot, "Fixture beta")
	if err != nil || len(fields) != 1 || fields[0] != "content_raw" || string(updated.Fields["content_raw"]) != "null" {
		t.Fatalf("updated=%+v fields=%v err=%v", updated, fields, err)
	}
	again, fields, err := enrichSnapshot(updated, "Fixture beta")
	if err != nil || len(fields) != 0 || string(again.Raw) != string(updated.Raw) {
		t.Fatalf("repeat fields=%v err=%v", fields, err)
	}
}

func TestEnrichCurrentConflictAndPlainSkip(t *testing.T) {
	ctx := t.Context()
	gateway, record := enrichFixture(t)
	gateway.beforePush = func() {
		value := "concurrent"
		base := record.ServerRevision
		response, err := Push(ctx, gateway.store, "alpha", PushSource{}, []PushItem{{GatewayMemoryID: &record.ID, BaseRevision: &base, Content: &value}})
		if err != nil || response.Results[0].Action != "updated" {
			t.Fatalf("competing write %+v %v", response, err)
		}
	}
	result, err := EnrichCurrent(ctx, gateway, "alpha", []string{record.ID}, true)
	if !errors.Is(err, ErrRecordConflict) || len(result.Items) != 1 || result.Items[0].Action != "conflict" {
		t.Fatalf("conflict %+v %v", result, err)
	}
	body, typ := "plain", "user"
	created, err := Push(ctx, gateway.store, "alpha", PushSource{}, []PushItem{{Content: &body, MemoryType: &typ}})
	if err != nil {
		t.Fatal(err)
	}
	id := *created.Results[0].GatewayMemoryID
	skip, err := EnrichCurrent(ctx, gateway, "alpha", []string{id}, true)
	if err != nil || skip.Items[0].Action != "skipped" || skip.Items[0].Reason == "" {
		t.Fatalf("plain skip %+v %v", skip, err)
	}
}

func TestEnrichCurrentSkipsSuperseded(t *testing.T) {
	ctx := t.Context()
	store := searchFixtureStore(t)
	item := importFixture("a36b4afa-be55-4436-8449-a9bb94df2372")
	item.SnapshotJSON = strings.Replace(item.SnapshotJSON, `"superseded_by":null`, `"superseded_by":"retired"`, 1)
	sum := sha256.Sum256([]byte(item.SnapshotJSON))
	item.SemanticHash = fmt.Sprintf("%x", sum)
	result, err := ImportCurrent(ctx, store, "alpha", ImportCurrentRequest{SourceNamespace: "fixture", SourceSHA256: strings.Repeat("a", 64), Memories: []ImportCurrentItem{item}})
	if err != nil || result.Results[0].Action != "created" {
		t.Fatalf("import %+v %v", result, err)
	}
	gateway := &structuredFixtureTransport{store: store}
	got, err := EnrichCurrent(ctx, gateway, "alpha", nil, true)
	if err != nil || len(got.Items) != 1 || got.Items[0].Action != "skipped" || got.Items[0].Reason != "superseded" || gateway.writes != 0 {
		t.Fatalf("superseded %+v %v", got, err)
	}
}
