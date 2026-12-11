package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/storage"
)

func TestMemoryMoveCLIUsesStableIDRevisionAndExplicitScopes(t *testing.T) {
	ctx := t.Context()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_MEMORY_MOVE_TEST_KEY", "memory-move-test-key")
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "memory-move-cli.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for _, ident := range []string{"alpha", "beta"} {
		if err := store.InsertProject(ctx, storage.Project{Ident: ident, ChannelName: ident, Kind: "adhoc"}); err != nil {
			t.Fatal(err)
		}
	}
	handler, err := gateway.NewHandler(store, "memory-move-test-key")
	if err != nil {
		t.Fatal(err)
	}
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	host := httptest.NewServer(handler)
	defer host.Close()
	configPath, err := config.DefaultClientPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := config.SaveClient(configPath, config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_MEMORY_MOVE_TEST_KEY"}); err != nil {
		t.Fatal(err)
	}
	content, memoryType := "move from the CLI", "user"
	created, err := memory.Push(ctx, store, "alpha", memory.PushSource{}, []memory.PushItem{{Content: &content, MemoryType: &memoryType}})
	if err != nil || len(created.Results) != 1 || created.Results[0].GatewayMemoryID == nil || created.Results[0].ServerRevision == nil {
		t.Fatalf("create record: %+v %v", created, err)
	}
	id, revision := *created.Results[0].GatewayMemoryID, *created.Results[0].ServerRevision
	args := []string{"memory", "move", "--source-project", "alpha", "--target-project", "beta", "--base-revision", strconv.FormatInt(revision, 10), id}
	output, err := runMemoryCLI(ctx, args...)
	var response memory.MoveResponse
	if err != nil || json.Unmarshal([]byte(output), &response) != nil || response.Action != "moved" || response.GatewayMemoryID != id || response.SourceProject != "alpha" || response.ProjectIdent != "beta" {
		t.Fatalf("move JSON=%q response=%+v err=%v", output, response, err)
	}
	output, err = runMemoryCLI(ctx, args...)
	if err != nil || json.Unmarshal([]byte(output), &response) != nil || response.Action != "already_moved" {
		t.Fatalf("idempotent move JSON=%q response=%+v err=%v", output, response, err)
	}
	if _, found := moveCLIRecord(t, store, "alpha", id); found {
		t.Fatal("CLI move left source membership")
	}
	if record, found := moveCLIRecord(t, store, "beta", id); !found || record.ID != id || record.Content != content {
		t.Fatalf("CLI target record=%+v found=%v", record, found)
	}
	if _, err := runMemoryCLI(ctx, "memory", "move", "--source-project", "alpha", "--target-project", "beta", id); err == nil {
		t.Fatal("move accepted a missing base revision")
	}
}

func moveCLIRecord(t *testing.T, store *storage.Store, project, id string) (storage.GatewayMemory, bool) {
	t.Helper()
	var record storage.GatewayMemory
	var found bool
	if err := store.WithGatewayMemoryTx(t.Context(), func(tx *storage.GatewayMemoryTx) error {
		var err error
		record, found, err = tx.Memory(t.Context(), project, id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return record, found
}
