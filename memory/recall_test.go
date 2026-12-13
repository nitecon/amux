package memory

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/nitecon/amux/storage"
)

func TestFilterCurrentRecords(t *testing.T) {
	fixture := &lookupFixture{records: map[string][]storage.GatewayMemory{
		"selected": {
			{ID: "b", ServerRevision: 1, UpdatedAt: 10, MemoryType: "user", Tags: []string{"one", "two"}},
			{ID: "a", ServerRevision: 2, UpdatedAt: 10, MemoryType: "user", Tags: []string{"two", "one"}},
			{ID: "c", ServerRevision: 3, UpdatedAt: 20, MemoryType: "reference", Tags: []string{"one"}},
		},
		"other": {{ID: "foreign", ServerRevision: 1, UpdatedAt: 50, MemoryType: "user", Tags: []string{"one", "two"}}},
	}, reads: map[string]int{}}
	got, err := FilterCurrentRecords(t.Context(), fixture, "selected", CurrentFilter{MemoryType: "user", Tags: []string{"one", "two"}, Limit: 1})
	if err != nil || len(got) != 1 || got[0].ID != "a" || !reflect.DeepEqual(fixture.pulls, []string{"selected"}) || len(fixture.reads) != 0 {
		t.Fatalf("filtered=%+v pulls=%v reads=%v err=%v", got, fixture.pulls, fixture.reads, err)
	}
	got, err = FilterCurrentRecords(t.Context(), fixture, "selected", CurrentFilter{})
	if err != nil || len(got) != 3 || got[0].ID != "c" || got[1].ID != "a" || got[2].ID != "b" {
		t.Fatalf("all=%+v err=%v", got, err)
	}
	before := len(fixture.pulls)
	if _, err := FilterCurrentRecords(t.Context(), fixture, "selected", CurrentFilter{Limit: -1}); err == nil || len(fixture.pulls) != before {
		t.Fatal("negative limit contacted gateway or succeeded")
	}
}

func TestFilterCurrentRecordsMatchesDescriptiveOrSourceAgent(t *testing.T) {
	ctx := t.Context()
	store := searchFixtureStore(t)
	item := importFixture("a36b4afa-be55-4436-8449-a9bb94df2372")
	item.SnapshotJSON = strings.Replace(item.SnapshotJSON, `"agent":null`, `"agent":"codex"`, 1)
	sum := sha256.Sum256([]byte(item.SnapshotJSON))
	item.SemanticHash = fmt.Sprintf("%x", sum)
	result, err := ImportCurrent(ctx, store, "alpha", ImportCurrentRequest{SourceNamespace: "fixture", SourceSHA256: strings.Repeat("a", 64), Memories: []ImportCurrentItem{item}})
	if err != nil || result.Results[0].Action != "created" {
		t.Fatalf("import=%+v %v", result, err)
	}
	gateway := &structuredFixtureTransport{store: store}
	want := "codex"
	got, err := FilterCurrentRecords(ctx, gateway, "alpha", CurrentFilter{Agent: &want})
	if err != nil || len(got) != 1 || got[0].ID != item.LegacyID {
		t.Fatalf("descriptive filter=%+v %v", got, err)
	}
	want = "execution-instance"
	if err = store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		record, _, err := tx.Memory(ctx, "alpha", item.LegacyID)
		if err != nil {
			return err
		}
		record.SourceAgentID = &want
		return tx.UpdateMemory(ctx, record)
	}); err != nil {
		t.Fatal(err)
	}
	got, err = FilterCurrentRecords(ctx, gateway, "alpha", CurrentFilter{Agent: &want})
	if err != nil || len(got) != 1 || got[0].ID != item.LegacyID {
		t.Fatalf("source agent filter=%+v %v", got, err)
	}
	got, err = FilterCurrentRecords(ctx, gateway, "private", CurrentFilter{Agent: &want})
	if err != nil || len(got) != 0 {
		t.Fatalf("scope leaked=%+v %v", got, err)
	}
}

func TestCurrentDescriptiveAgentRejectsStaleAndConflictingPlainStamps(t *testing.T) {
	record := storage.GatewayMemory{ID: "fixture", ProjectIdent: "alpha", ServerRevision: 3}
	stamps := map[string]importStamp{"one": {Revision: 2, Metadata: json.RawMessage(`{"agent":"old"}`)}}
	set := func() {
		raw, err := json.Marshal(map[string]any{importProvenanceKey: importProvenance{Kind: "agent-memory-import-v1", Sources: stamps}})
		if err != nil {
			t.Fatal(err)
		}
		record.Provenance = json.RawMessage(raw)
	}
	set()
	if got, err := currentDescriptiveAgent(record); err != nil || got != nil {
		t.Fatalf("stale stamp=%v %v", got, err)
	}
	stamps["one"] = importStamp{Revision: 3, Metadata: json.RawMessage(`{"agent":"codex"}`)}
	set()
	if got, err := currentDescriptiveAgent(record); err != nil || got == nil || *got != "codex" {
		t.Fatalf("current stamp=%v %v", got, err)
	}
	stamps["two"] = importStamp{Revision: 3, Metadata: json.RawMessage(`{"agent":"claude"}`)}
	set()
	if _, err := currentDescriptiveAgent(record); err == nil {
		t.Fatal("conflicting descriptive agents accepted")
	}
	stamps = map[string]importStamp{"null": {Revision: 3, Metadata: json.RawMessage(`{"agent":null}`)}}
	set()
	if got, err := currentDescriptiveAgent(record); err != nil || got != nil {
		t.Fatalf("null agent=%v %v", got, err)
	}
}

func TestFilterCurrentRecordsIgnoresEmptyTagFilters(t *testing.T) {
	fixture := &lookupFixture{records: map[string][]storage.GatewayMemory{"selected": {{ID: "a", ServerRevision: 1, MemoryType: "user", Tags: []string{"one"}}}}, reads: map[string]int{}}
	got, err := FilterCurrentRecords(t.Context(), fixture, "selected", CurrentFilter{Tags: []string{"", " ", " one ", "one"}})
	if err != nil || len(got) != 1 || got[0].ID != "a" {
		t.Fatalf("normalized filter %+v %v", got, err)
	}
	got, err = FilterCurrentRecords(t.Context(), fixture, "selected", CurrentFilter{Tags: []string{"", " "}})
	if err != nil || len(got) != 1 {
		t.Fatalf("empty filter %+v %v", got, err)
	}
}

func TestFilterCurrentRecordsHidesOnlyCurrentSupersession(t *testing.T) {
	const hidden = "a36b4afa-be55-4436-8449-a9bb94df2372"
	provenance := func(revision int64) any {
		return map[string]any{importProvenanceKey: importProvenance{Kind: "agent-memory-import-v1", Sources: map[string]importStamp{"fixture": {Revision: revision, Metadata: json.RawMessage(`{"superseded_by":"replacement"}`)}}}}
	}
	fixture := &lookupFixture{records: map[string][]storage.GatewayMemory{"selected": {
		{ID: hidden, ProjectIdent: "selected", ServerRevision: 1, Provenance: provenance(1)},
		{ID: "stale-receipt", ProjectIdent: "selected", ServerRevision: 2, Provenance: provenance(1)},
	}}, reads: map[string]int{}}
	got, err := FilterCurrentRecords(t.Context(), fixture, "selected", CurrentFilter{})
	if err != nil || len(got) != 1 || got[0].ID != "stale-receipt" {
		t.Fatalf("visible=%+v error=%v", got, err)
	}
	record, err := CurrentRecord(t.Context(), fixture, "selected", hidden)
	if err != nil || record.ID != hidden {
		t.Fatalf("explicit current lookup lost superseded record: %+v %v", record, err)
	}
}
