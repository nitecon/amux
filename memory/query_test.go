package memory

import (
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/nitecon/amux/storage"
)

func TestGatewayMemorySearchAndDiscoveryReadRetainedRows(t *testing.T) {
	ctx := context.Background()
	s, err := openMemoryFixture(ctx, filepath.Join(t.TempDir(), "gateway-memories.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	for _, ident := range []string{"alpha", "tomb-only", GlobalScopeIdent} {
		if err := s.InsertProject(ctx, storage.Project{Ident: ident, ChannelName: ident, Kind: "adhoc"}); err != nil {
			t.Fatal(err)
		}
	}
	insert := func(id, project string, revision, updated int64, tombstoned any, content, memoryType, tags, hash string) {
		t.Helper()
		var parsedTags []string
		if err := json.Unmarshal([]byte(tags), &parsedTags); err != nil {
			t.Fatal(err)
		}
		var tombstone *int64
		if tombstoned != nil {
			value := tombstoned.(int64)
			tombstone = &value
		}
		record := storage.GatewayMemory{ID: id, ProjectIdent: project, ServerRevision: revision, Content: content, MemoryType: memoryType, Tags: parsedTags, ContentHash: hash, SourceAgentID: strPtr("agent-x"), SourceHostname: strPtr("host-a"), SourceClient: strPtr("client-a"), SourceClientVersion: strPtr("1.0"), Provenance: json.RawMessage(`{"source":"fixture"}`), CreatedAt: 10, UpdatedAt: updated, TombstonedAt: tombstone, ConceptHash: strPtr("concept-hash"), OKF: json.RawMessage(`{"format":"okf"}`)}
		err := s.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error { return tx.InsertMemory(ctx, record) })
		if err != nil {
			t.Fatal(err)
		}
	}
	insert("alpha-r1", "alpha", 1, 100, nil, "older memory", "project", `["go","storage","quote\"tag"]`, "hash-1")
	insert("alpha-r2", "alpha", 2, 300, nil, "newer tied memory", "project", `["go"]`, "hash-2")
	insert("alpha-r3", "alpha", 3, 300, nil, "latest tied memory", "project", `["rust"]`, "hash-3")
	insert("alpha-deleted", "alpha", 4, 400, int64(450), "deleted memory", "project", `["go"]`, "hash-4")
	insert("only-deleted", "tomb-only", 7, 700, int64(750), "gone", "feedback", `["old"]`, "hash-7")
	insert("global-r2", GlobalScopeIdent, 2, 200, nil, "global preference", "user", `["favorite"]`, "hash-g")

	response, err := Search(ctx, s, "ALPHA", SearchFilters{SinceRevision: int64Ptr(2), MemoryType: " PROJECT ", Tag: "rust"})
	if err != nil || response.ProjectIdent != "alpha" || response.ServerRevision != 4 || len(response.Memories) != 1 || response.Memories[0].ID != "alpha-r3" {
		t.Fatalf("filtered memory search=%+v err=%v", response, err)
	}
	quoted, err := Search(ctx, s, "alpha", SearchFilters{Tag: ` quote"tag `, Query: " older% "})
	if err != nil || len(quoted.Memories) != 1 || quoted.Memories[0].ID != "alpha-r1" {
		t.Fatalf("escaped tag and wildcard search=%+v err=%v", quoted, err)
	}
	zero := uint64(0)
	one, err := Search(ctx, s, "alpha", SearchFilters{Limit: &zero})
	if err != nil || len(one.Memories) != 1 || one.Memories[0].ID != "alpha-r3" {
		t.Fatalf("explicit zero limit should select one newest memory: %+v err=%v", one, err)
	}
	ordered, err := Search(ctx, s, "alpha", SearchFilters{})
	if err != nil || ordered.ServerRevision != 4 || len(ordered.Memories) != 3 {
		t.Fatalf("default memory search=%+v err=%v", ordered, err)
	}
	gotOrder := []string{ordered.Memories[0].ID, ordered.Memories[1].ID, ordered.Memories[2].ID}
	if !reflect.DeepEqual(gotOrder, []string{"alpha-r3", "alpha-r2", "alpha-r1"}) {
		t.Fatalf("updated_at/server_revision order=%v", gotOrder)
	}
	withTombstones, err := Search(ctx, s, "alpha", SearchFilters{SinceRevision: int64Ptr(3), IncludeTombstones: true})
	if err != nil || withTombstones.ServerRevision != 4 || len(withTombstones.Memories) != 1 || withTombstones.Memories[0].ID != "alpha-deleted" || !withTombstones.Memories[0].Tombstone {
		t.Fatalf("tombstone search=%+v err=%v", withTombstones, err)
	}
	if _, err := Search(ctx, s, "missing", SearchFilters{}); err != nil {
		t.Fatalf("storage read should not impose project existence: %v", err)
	}

	discovery, err := Projects(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	if len(discovery.Projects) != 3 {
		t.Fatalf("memory project discovery=%+v", discovery)
	}
	want := []Project{
		{ProjectIdent: GlobalScopeIdent, MemoryCount: 1, ServerRevision: 2},
		{ProjectIdent: "alpha", MemoryCount: 3, ServerRevision: 4},
		{ProjectIdent: "tomb-only", MemoryCount: 0, ServerRevision: 7},
	}
	if !reflect.DeepEqual(discovery.Projects, want) {
		t.Fatalf("discovery projects=%+v want=%+v", discovery.Projects, want)
	}
}

func TestGatewayMemoryFreshProfileHasEmptyReadResults(t *testing.T) {
	ctx := context.Background()
	s, err := openMemoryFixture(ctx, filepath.Join(t.TempDir(), "fresh-gateway-memory.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := s.InsertProject(ctx, storage.Project{Ident: "fresh", ChannelName: "fresh", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	response, err := Search(ctx, s, "fresh", SearchFilters{})
	if err != nil || response.ProjectIdent != "fresh" || response.ServerRevision != 0 || response.Memories == nil || len(response.Memories) != 0 {
		t.Fatalf("fresh memory listing=%+v err=%v", response, err)
	}
	discovery, err := Projects(ctx, s)
	if err != nil || discovery.Projects == nil || len(discovery.Projects) != 0 {
		t.Fatalf("fresh memory discovery=%+v err=%v", discovery, err)
	}
}

func TestGatewayMemoryPullPagesRevisionsAndSeparatesTombstones(t *testing.T) {
	ctx := context.Background()
	s, err := openMemoryFixture(ctx, filepath.Join(t.TempDir(), "gateway-memory-pull.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	for _, ident := range []string{"pull", GlobalScopeIdent} {
		if err := s.InsertProject(ctx, storage.Project{Ident: ident, ChannelName: ident, Kind: "adhoc"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, item := range []struct {
		id, project, content, hash string
		revision, updated          int64
		tombstoned                 any
	}{
		{"r1", "pull", "one", "h1", 1, 10, nil},
		{"r2", "pull", "two", "h2", 2, 20, int64(25)},
		{"r3", "pull", "three", "h3", 3, 30, nil},
		{"r4", "pull", "four", "h4", 4, 40, int64(45)},
		{"global1", GlobalScopeIdent, "global", "hg", 1, 10, nil},
	} {
		var tombstone *int64
		if item.tombstoned != nil {
			value := item.tombstoned.(int64)
			tombstone = &value
		}
		record := storage.GatewayMemory{ID: item.id, ProjectIdent: item.project, ServerRevision: item.revision, Content: item.content, MemoryType: "project", Tags: []string{}, ContentHash: item.hash, CreatedAt: 1, UpdatedAt: item.updated, TombstonedAt: tombstone}
		err := s.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error { return tx.InsertMemory(ctx, record) })
		if err != nil {
			t.Fatal(err)
		}
	}
	onePage, err := Pull(ctx, s, "PULL", PullRequest{
		PageSize: uint64Ptr(2), IncludeTombstones: true,
		Known: []KnownRevision{{GatewayMemoryID: "r1", ServerRevision: 0}, {GatewayMemoryID: "r3", ServerRevision: 2}, {GatewayMemoryID: "missing", ServerRevision: 0}},
	})
	if err != nil || onePage.ProjectIdent != "pull" || onePage.ServerRevision != 4 || onePage.SinceRevision != 0 || onePage.NextSinceRevision != 2 || !onePage.HasMore {
		t.Fatalf("first memory pull page=%+v err=%v", onePage, err)
	}
	if len(onePage.Memories) != 1 || onePage.Memories[0].ID != "r1" || len(onePage.Tombstones) != 1 || onePage.Tombstones[0].GatewayMemoryID != "r2" || len(onePage.Conflicts) != 2 {
		t.Fatalf("memory pull page shape=%+v", onePage)
	}
	if onePage.Conflicts[0].Reason != "remote revision moved since base" || onePage.Conflicts[1].RemoteServerRevision != 3 {
		t.Fatalf("memory pull conflicts=%+v", onePage.Conflicts)
	}
	secondPage, err := Pull(ctx, s, "pull", PullRequest{SinceRevision: int64Ptr(onePage.NextSinceRevision), PageSize: uint64Ptr(2), IncludeTombstones: true})
	if err != nil || secondPage.HasMore || secondPage.NextSinceRevision != 4 || len(secondPage.Memories) != 1 || len(secondPage.Tombstones) != 1 {
		t.Fatalf("second memory pull page=%+v err=%v", secondPage, err)
	}
	withoutTombstones, err := Pull(ctx, s, "pull", PullRequest{IncludeTombstones: false})
	if err != nil || withoutTombstones.HasMore || len(withoutTombstones.Memories) != 2 || len(withoutTombstones.Tombstones) != 0 || withoutTombstones.NextSinceRevision != 4 {
		t.Fatalf("memory pull without tombstones=%+v err=%v", withoutTombstones, err)
	}
	negativeSince := int64(-5)
	clamped, err := Pull(ctx, s, "pull", PullRequest{SinceRevision: &negativeSince, PageSize: uint64Ptr(1), IncludeTombstones: true})
	if err != nil || clamped.SinceRevision != 0 || clamped.NextSinceRevision != 1 || !clamped.HasMore {
		t.Fatalf("negative since_revision should clamp to zero: %+v err=%v", clamped, err)
	}
	zeroPage, err := Pull(ctx, s, GlobalScopeIdent, PullRequest{PageSize: uint64Ptr(0), IncludeTombstones: true})
	if err != nil || zeroPage.ProjectIdent != GlobalScopeIdent || len(zeroPage.Memories) != 1 || zeroPage.NextSinceRevision != 1 || zeroPage.HasMore {
		t.Fatalf("zero-sized global pull should clamp to one: %+v err=%v", zeroPage, err)
	}
}

func uint64Ptr(value uint64) *uint64 { return &value }
