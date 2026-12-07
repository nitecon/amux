package memory

import (
	"context"
	"testing"

	"github.com/nitecon/amux/storage"
)

type lookupFixture struct {
	records     map[string][]storage.GatewayMemory
	reads       map[string]int
	inventories int
}

func (f *lookupFixture) MemoryProjects(context.Context) (*ProjectsResponse, error) {
	f.inventories++
	var projects []Project
	for scope := range f.records {
		projects = append(projects, Project{ProjectIdent: scope, MemoryCount: int64(len(f.records[scope]))})
	}
	return &ProjectsResponse{Projects: projects}, nil
}

func TestLookupRejectsInvalidBatchBeforeGatewayAccess(t *testing.T) {
	fixture := &lookupFixture{}
	for _, ids := range [][]string{nil, make([]string, 101)} {
		if _, err := ResolveCurrentIDs(t.Context(), fixture, ids); err == nil {
			t.Fatalf("accepted %d IDs", len(ids))
		}
	}
	if fixture.inventories != 0 {
		t.Fatal("invalid batch queried gateway")
	}
}
func (f *lookupFixture) PullMemories(_ context.Context, project string, _ PullRequest) (*PullResponse, error) {
	return &PullResponse{ProjectIdent: project, Memories: f.records[project]}, nil
}
func (f *lookupFixture) PushMemoriesWithSource(context.Context, string, PushSource, []PushItem) (*PushResponse, error) {
	panic("unexpected write")
}
func (f *lookupFixture) GetMemory(_ context.Context, project, id string) (storage.GatewayMemory, error) {
	f.reads[project+id]++
	for _, record := range f.records[project] {
		if record.ID == id {
			return record, nil
		}
	}
	return storage.GatewayMemory{}, ErrRecordNotFound
}

func TestLookupCurrentIDsAmbiguousExactOrderAndUniqueAccess(t *testing.T) {
	first := storage.GatewayMemory{ID: "abcd1111-0000-4000-8000-000000000001", ProjectIdent: "one", ServerRevision: 1}
	second := storage.GatewayMemory{ID: "abcd2222-0000-4000-8000-000000000002", ProjectIdent: "two", ServerRevision: 1}
	fixture := &lookupFixture{records: map[string][]storage.GatewayMemory{"one": {first}, "two": {second}}, reads: make(map[string]int)}
	ids := []string{"abcd", first.ID, first.ID[:8], "ffff", "abc"}
	resolved, err := ResolveCurrentIDs(t.Context(), fixture, ids)
	if err != nil || resolved[0].Error != "memory ID prefix is ambiguous" || resolved[1].Memory.ID != first.ID || resolved[2].Memory.ID != first.ID || resolved[3].Error == "" || resolved[4].Error == "" || len(fixture.reads) != 0 {
		t.Fatalf("resolve=%+v reads=%v err=%v", resolved, fixture.reads, err)
	}
	got, err := GetCurrentIDs(t.Context(), fixture, ids)
	if err != nil || got[0].Error == "" || got[1].Memory.ID != first.ID || got[2].Memory.ID != first.ID || got[3].Error == "" || fixture.reads["one"+first.ID] != 1 || len(fixture.reads) != 1 {
		t.Fatalf("get=%+v reads=%v err=%v", got, fixture.reads, err)
	}
}
