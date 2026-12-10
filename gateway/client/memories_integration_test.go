package client_test

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/nitecon/amux/gateway"
	"github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/storage"
)

func TestMemoryClientGatewayCRUDAndRevisionExchange(t *testing.T) {
	ctx := t.Context()
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "memories.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.InsertProject(ctx, storage.Project{Ident: "memory-fixture", ChannelName: "fixture", RoomID: "memory", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	handler, err := gateway.NewHandler(store, "memory-fixture-key")
	if err != nil {
		t.Fatal(err)
	}
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	host := httptest.NewServer(handler)
	defer host.Close()
	client, err := client.New(host.URL, "memory-fixture-key", host.Client())
	if err != nil {
		t.Fatal(err)
	}

	firstContent, memoryType := "first durable lesson", "reference"
	tags := []string{"retrieval", "go"}
	created, err := client.PushMemories(ctx, "memory-fixture", []memory.PushItem{{Content: &firstContent, MemoryType: &memoryType, Tags: &tags}})
	if err != nil {
		t.Fatal(err)
	}
	first := onlyMemoryPushResult(t, created, "created")
	if first.GatewayMemoryID == nil || *first.GatewayMemoryID == "" || first.ServerRevision == nil || *first.ServerRevision != 1 {
		t.Fatalf("create result = %+v", first)
	}
	firstID, firstRevision := *first.GatewayMemoryID, *first.ServerRevision

	listed, err := client.SearchMemories(ctx, "memory-fixture", memory.SearchFilters{Query: "durable lesson", MemoryType: "reference", Tag: "retrieval"})
	if err != nil || listed.ProjectIdent != "memory-fixture" || len(listed.Memories) != 1 || listed.Memories[0].ID != firstID || listed.Memories[0].Content != firstContent {
		t.Fatalf("filtered list = %+v, err=%v", listed, err)
	}

	updatedContent := "revised durable lesson"
	updated, err := client.PushMemories(ctx, "memory-fixture", []memory.PushItem{{GatewayMemoryID: &firstID, BaseRevision: &firstRevision, Content: &updatedContent}})
	if err != nil {
		t.Fatal(err)
	}
	updateResult := onlyMemoryPushResult(t, updated, "updated")
	if updateResult.ServerRevision == nil || *updateResult.ServerRevision != 2 {
		t.Fatalf("update result = %+v", updateResult)
	}

	staleContent := "stale replacement"
	conflicted, err := client.PushMemories(ctx, "memory-fixture", []memory.PushItem{{GatewayMemoryID: &firstID, BaseRevision: &firstRevision, Content: &staleContent}})
	if err != nil {
		t.Fatalf("stale base should be a domain conflict in a successful HTTP response: %v", err)
	}
	conflict := onlyMemoryPushResult(t, conflicted, "conflict")
	if conflict.Conflict == nil || conflict.Conflict.RemoteServerRevision != 2 {
		t.Fatalf("conflict result = %+v", conflict)
	}

	secondContent := "second durable lesson"
	secondCreated, err := client.PushMemories(ctx, "memory-fixture", []memory.PushItem{{Content: &secondContent, MemoryType: &memoryType}})
	if err != nil {
		t.Fatal(err)
	}
	second := onlyMemoryPushResult(t, secondCreated, "created")
	if second.GatewayMemoryID == nil || second.ServerRevision == nil || *second.ServerRevision != 3 {
		t.Fatalf("second create result = %+v", second)
	}

	pageSize := uint64(1)
	includeTombstones := true
	firstPage, err := client.PullMemories(ctx, "memory-fixture", memory.PullRequest{PageSize: &pageSize, IncludeTombstones: includeTombstones})
	if err != nil || len(firstPage.Memories) != 1 || firstPage.Memories[0].ID != firstID || !firstPage.HasMore || firstPage.NextSinceRevision != 2 {
		t.Fatalf("first pull page = %+v, err=%v", firstPage, err)
	}
	since := firstPage.NextSinceRevision
	secondPage, err := client.PullMemories(ctx, "memory-fixture", memory.PullRequest{SinceRevision: &since, IncludeTombstones: true})
	if err != nil || len(secondPage.Memories) != 1 || secondPage.Memories[0].ID != *second.GatewayMemoryID || secondPage.HasMore {
		t.Fatalf("second pull page = %+v, err=%v", secondPage, err)
	}

	deleteBase := updateResult.ServerRevision
	deleted, err := client.PushMemories(ctx, "memory-fixture", []memory.PushItem{{GatewayMemoryID: &firstID, BaseRevision: deleteBase, Deleted: true}})
	if err != nil {
		t.Fatal(err)
	}
	deleteResult := onlyMemoryPushResult(t, deleted, "tombstoned")
	if deleteResult.ServerRevision == nil || *deleteResult.ServerRevision != 4 {
		t.Fatalf("delete result = %+v", deleteResult)
	}

	thirdRevision := secondPage.ServerRevision
	withTombstones, err := client.PullMemories(ctx, "memory-fixture", memory.PullRequest{SinceRevision: &thirdRevision, IncludeTombstones: true, Known: []memory.KnownRevision{{GatewayMemoryID: firstID}}})
	if err != nil || len(withTombstones.Tombstones) != 0 || len(withTombstones.MissingIDs) != 1 || withTombstones.MissingIDs[0] != firstID {
		t.Fatalf("missing memory pull = %+v, err=%v", withTombstones, err)
	}
	withoutTombstones, err := client.PullMemories(ctx, "memory-fixture", memory.PullRequest{SinceRevision: &thirdRevision, IncludeTombstones: false})
	if err != nil || len(withoutTombstones.Tombstones) != 0 || len(withoutTombstones.Memories) != 0 {
		t.Fatalf("non-tombstone pull = %+v, err=%v", withoutTombstones, err)
	}
}

func onlyMemoryPushResult(t *testing.T, response *memory.PushResponse, action string) memory.PushResult {
	t.Helper()
	if response == nil || len(response.Results) != 1 || response.Results[0].Action != action {
		t.Fatalf("push response = %+v, want one %q result", response, action)
	}
	return response.Results[0]
}
