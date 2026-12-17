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
	tests := []struct {
		name    string
		filter  CurrentFilter
		want    []string
		wantErr bool
	}{
		{name: "matching tags and limit", filter: CurrentFilter{MemoryType: "user", Tags: []string{"one", "two"}, Limit: 1}, want: []string{"a"}},
		{name: "all ordered by update and ID", want: []string{"c", "a", "b"}},
		{name: "negative limit", filter: CurrentFilter{Limit: -1}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fixture.pulls = nil
			got, err := FilterCurrentRecords(t.Context(), fixture, "selected", tt.filter)
			if (err != nil) != tt.wantErr {
				t.Fatalf("filter error\n Recv: %v\n Want error: %v", err, tt.wantErr)
			}
			var ids, pulls []string
			for _, record := range got {
				ids = append(ids, record.ID)
			}
			if !tt.wantErr {
				pulls = []string{"selected"}
			}
			if !reflect.DeepEqual(ids, tt.want) || !reflect.DeepEqual(fixture.pulls, pulls) || len(fixture.reads) != 0 {
				t.Errorf("filtered records and requests\n Recv: IDs=%#v pulls=%#v reads=%#v\n Want: IDs=%#v pulls=%#v no reads", ids, fixture.pulls, fixture.reads, tt.want, pulls)
			}
		})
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
	tests := []struct {
		name, project string
		want          int
	}{
		{name: "source agent matches", project: "alpha", want: 1},
		{name: "private scope excludes project record", project: "private"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := FilterCurrentRecords(ctx, gateway, tt.project, CurrentFilter{Agent: &want})
			if err != nil || len(got) != tt.want || (tt.want == 1 && got[0].ID != item.LegacyID) {
				t.Errorf("FilterCurrentRecords(%q)\n Recv: %#v, %v\n Want: %d matching records, <nil>", tt.project, got, err, tt.want)
			}
		})
	}
}

func TestCurrentDescriptiveAgentRejectsStaleAndConflictingPlainStamps(t *testing.T) {
	tests := []struct {
		name    string
		stamps  map[string]importStamp
		want    string
		wantErr bool
	}{
		{name: "stale stamp", stamps: map[string]importStamp{"one": {Revision: 2, Metadata: json.RawMessage(`{"agent":"old"}`)}}},
		{name: "current stamp", stamps: map[string]importStamp{"one": {Revision: 3, Metadata: json.RawMessage(`{"agent":"codex"}`)}}, want: "codex"},
		{name: "conflicting agents", stamps: map[string]importStamp{
			"one": {Revision: 3, Metadata: json.RawMessage(`{"agent":"codex"}`)},
			"two": {Revision: 3, Metadata: json.RawMessage(`{"agent":"claude"}`)},
		}, wantErr: true},
		{name: "null agent", stamps: map[string]importStamp{"null": {Revision: 3, Metadata: json.RawMessage(`{"agent":null}`)}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw, err := json.Marshal(map[string]any{importProvenanceKey: importProvenance{Kind: "agent-memory-import-v1", Sources: tt.stamps}})
			if err != nil {
				t.Fatal(err)
			}
			record := storage.GatewayMemory{ID: "fixture", ProjectIdent: "alpha", ServerRevision: 3, Provenance: json.RawMessage(raw)}
			got, err := currentDescriptiveAgent(record)
			if (err != nil) != tt.wantErr {
				t.Fatalf("currentDescriptiveAgent error\n Recv: %v\n Want error: %v", err, tt.wantErr)
			}
			if tt.wantErr {
				return
			}
			if tt.want == "" {
				if got != nil {
					t.Errorf("currentDescriptiveAgent\n Recv: %q\n Want: <nil>", *got)
				}
			} else if got == nil || *got != tt.want {
				t.Errorf("currentDescriptiveAgent\n Recv: %#v\n Want: %q", got, tt.want)
			}
		})
	}
}

func TestFilterCurrentRecordsIgnoresEmptyTagFilters(t *testing.T) {
	fixture := &lookupFixture{records: map[string][]storage.GatewayMemory{"selected": {{ID: "a", ServerRevision: 1, MemoryType: "user", Tags: []string{"one"}}}}, reads: map[string]int{}}
	tests := []struct {
		name string
		tags []string
	}{
		{name: "normalized tags", tags: []string{"", " ", " one ", "one"}},
		{name: "empty tags", tags: []string{"", " "}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := FilterCurrentRecords(t.Context(), fixture, "selected", CurrentFilter{Tags: tt.tags})
			if err != nil || len(got) != 1 || got[0].ID != "a" {
				t.Errorf("FilterCurrentRecords(%q)\n Recv: %#v, %v\n Want: record a, <nil>", tt.tags, got, err)
			}
		})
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
