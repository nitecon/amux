package client_test

import (
	"context"
	"errors"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/nitecon/amux/gateway"
	"github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/storage"
)

func TestMemoryMoveClientGatewayCASAndRetry(t *testing.T) {
	ctx := t.Context()
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "memory-move.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for _, project := range []string{"source", "target"} {
		if err := store.InsertProject(ctx, storage.Project{Ident: project, ChannelName: project, Kind: "adhoc"}); err != nil {
			t.Fatal(err)
		}
	}
	handler, err := gateway.NewHandler(store, "move-key")
	if err != nil {
		t.Fatal(err)
	}
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	host := httptest.NewServer(handler)
	defer host.Close()
	api, err := client.New(host.URL, "move-key", host.Client())
	if err != nil {
		t.Fatal(err)
	}
	content, memoryType := "stable move", "reference"
	created, err := api.PushMemories(ctx, "source", []memory.PushItem{{Content: &content, MemoryType: &memoryType}})
	if err != nil || len(created.Results) != 1 || created.Results[0].GatewayMemoryID == nil || created.Results[0].ServerRevision == nil {
		t.Fatalf("create: %+v %v", created, err)
	}
	id, revision := *created.Results[0].GatewayMemoryID, *created.Results[0].ServerRevision
	moved, err := api.MoveMemory(ctx, "source", id, "target", revision)
	if err != nil || moved.Action != "moved" || moved.GatewayMemoryID != id || moved.ProjectIdent != "target" {
		t.Fatalf("move: %+v %v", moved, err)
	}
	retry, err := api.MoveMemory(ctx, "source", id, "target", revision)
	if err != nil || retry.Action != "already_moved" || retry.ServerRevision != moved.ServerRevision {
		t.Fatalf("retry: %+v %v", retry, err)
	}
	if _, err := api.GetMemory(ctx, "source", id); err == nil {
		t.Fatal("moved row remained in source scope")
	}
	current, err := api.GetMemory(ctx, "target", id)
	if err != nil || current.Content != content || current.ServerRevision != moved.ServerRevision {
		t.Fatalf("target current=%+v err=%v", current, err)
	}

	secondContent := "stale move"
	second, err := api.PushMemories(ctx, "source", []memory.PushItem{{Content: &secondContent, MemoryType: &memoryType}})
	if err != nil || len(second.Results) != 1 || second.Results[0].GatewayMemoryID == nil || second.Results[0].ServerRevision == nil {
		t.Fatalf("create second: %+v %v", second, err)
	}
	secondID, oldRevision := *second.Results[0].GatewayMemoryID, *second.Results[0].ServerRevision
	updated := "changed source"
	if _, err := api.PushMemories(ctx, "source", []memory.PushItem{{GatewayMemoryID: &secondID, BaseRevision: &oldRevision, Content: &updated}}); err != nil {
		t.Fatal(err)
	}
	if _, err := api.MoveMemory(ctx, "source", secondID, "target", oldRevision); err == nil {
		t.Fatal("stale move did not conflict")
	}
	badCredential, err := client.New(host.URL, "wrong-key", host.Client())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := badCredential.MoveMemory(ctx, "source", secondID, "target", oldRevision+1); err == nil {
		t.Fatal("wrong gateway credential moved a record")
	}
	var response *client.HTTPError
	if _, err := badCredential.GetMemory(ctx, "source", secondID); err == nil || !errors.As(err, &response) || response.Status != 401 {
		t.Fatalf("wrong credential read error=%v", err)
	}
	if current, err := api.GetMemory(ctx, "source", secondID); err != nil || current.Content != updated {
		t.Fatalf("unauthorized move changed source: %+v %v", current, err)
	}
}
