package memory

import (
	"reflect"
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
