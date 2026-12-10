package memory

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nitecon/amux/storage"
)

func TestResolveScopedMutationIDNoCountedReads(t *testing.T) {
	first := storage.GatewayMemory{ID: "abcd1111-0000-4000-8000-000000000001", ProjectIdent: "one", ServerRevision: 1}
	second := storage.GatewayMemory{ID: "abcd2222-0000-4000-8000-000000000002", ProjectIdent: "one", ServerRevision: 2}
	other := storage.GatewayMemory{ID: "beef1111-0000-4000-8000-000000000003", ProjectIdent: "two", ServerRevision: 1}
	f := &lookupFixture{records: map[string][]storage.GatewayMemory{"one": {first, second}, "two": {other}}, reads: map[string]int{}}
	if id, err := ResolveScopedCurrentID(t.Context(), f, "one", first.ID); err != nil || id != first.ID || len(f.pulls) != 0 {
		t.Fatalf("exact=%q pulls=%v err=%v", id, f.pulls, err)
	}
	if _, err := ResolveScopedCurrentID(t.Context(), f, "one", "abc"); err == nil || len(f.pulls) != 0 {
		t.Fatalf("short prefix err=%v pulls=%v", err, f.pulls)
	}
	if _, err := ResolveScopedCurrentID(t.Context(), f, "one", "abcd"); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("ambiguous err=%v", err)
	}
	if _, err := ResolveScopedCurrentID(t.Context(), f, "one", "beef"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("foreign err=%v", err)
	}
	if id, err := ResolveScopedCurrentID(t.Context(), f, "one", "ABCD1111"); err != nil || id != first.ID {
		t.Fatalf("resolved=%q err=%v", id, err)
	}
	if len(f.reads) != 0 || f.inventories != 0 {
		t.Fatalf("counted/cross-scope reads=%v inventories=%d", f.reads, f.inventories)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := ResolveScopedCurrentID(ctx, f, "one", first.ID); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled err=%v", err)
	}
}

type lookupFixture struct {
	records     map[string][]storage.GatewayMemory
	reads       map[string]int
	inventories int
	pulls       []string
	readErrors  map[string]error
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
	f.pulls = append(f.pulls, project)
	return &PullResponse{ProjectIdent: project, Memories: f.records[project]}, nil
}

func TestScopedCurrentIDsUseOnlySelectedProject(t *testing.T) {
	first := storage.GatewayMemory{ID: "abcd1111-0000-4000-8000-000000000001", ProjectIdent: "one", ServerRevision: 1}
	other := storage.GatewayMemory{ID: "abcd2222-0000-4000-8000-000000000002", ProjectIdent: "two", ServerRevision: 1}
	fixture := &lookupFixture{records: map[string][]storage.GatewayMemory{"one": {first}, "two": {other}}, reads: make(map[string]int)}
	for _, ids := range [][]string{nil, make([]string, 101), {"abc", "abcd"}} {
		if _, err := GetScopedCurrentIDs(t.Context(), fixture, "one", ids); err == nil {
			t.Fatalf("accepted invalid batch %v", ids)
		}
	}
	if len(fixture.pulls) != 0 || fixture.inventories != 0 {
		t.Fatal("invalid batch contacted gateway")
	}
	got, err := GetScopedCurrentIDs(t.Context(), fixture, "one", []string{"abcd", first.ID, "ffff"})
	if err != nil || len(got) != 3 || got[0].Memory == nil || got[0].Memory.ID != first.ID || got[1].Memory == nil || got[2].Error == "" || fixture.reads["one"+first.ID] != 1 || len(fixture.reads) != 1 || len(fixture.pulls) != 1 || fixture.pulls[0] != "one" || fixture.inventories != 0 {
		t.Fatalf("got=%+v reads=%v pulls=%v inventories=%d err=%v", got, fixture.reads, fixture.pulls, fixture.inventories, err)
	}
}
func (f *lookupFixture) PushMemoriesWithSource(context.Context, string, PushSource, []PushItem) (*PushResponse, error) {
	panic("unexpected write")
}
func (f *lookupFixture) GetMemory(_ context.Context, project, id string) (storage.GatewayMemory, error) {
	f.reads[project+id]++
	if err := f.readErrors[project+id]; err != nil {
		return storage.GatewayMemory{}, err
	}
	for _, record := range f.records[project] {
		if record.ID == id {
			return record, nil
		}
	}
	return storage.GatewayMemory{}, ErrRecordNotFound
}

func TestScopedCurrentIDsReturnsPartialResultsOnReadFailure(t *testing.T) {
	first := storage.GatewayMemory{ID: "abcd1111-0000-4000-8000-000000000001", ProjectIdent: "one", ServerRevision: 1}
	second := storage.GatewayMemory{ID: "beef1111-0000-4000-8000-000000000002", ProjectIdent: "one", ServerRevision: 2}
	failed := errors.New("read failed")
	fixture := &lookupFixture{records: map[string][]storage.GatewayMemory{"one": {first, second}}, reads: map[string]int{}, readErrors: map[string]error{"one" + first.ID: failed}}
	got, err := GetScopedCurrentIDs(t.Context(), fixture, "one", []string{first.ID, "abcd", "beef"})
	if !errors.Is(err, failed) || len(got) != 3 || got[0].Error == "" || got[1].Error == "" || got[2].Memory == nil || got[2].Memory.ID != second.ID || fixture.reads["one"+first.ID] != 1 {
		t.Fatalf("partial=%+v reads=%v err=%v", got, fixture.reads, err)
	}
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
