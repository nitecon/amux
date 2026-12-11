package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/storage"
)

func TestMemoryPruneCLIRequiresExplicitApply(t *testing.T) {
	ctx := t.Context()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_PRUNE_KEY", "private-prune-key")
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "prune.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err = store.InsertProject(ctx, storage.Project{Ident: "alpha", ChannelName: "alpha", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	id := uuid.NewString()
	old := time.Now().Add(-100 * 24 * time.Hour).UnixMilli()
	if err = store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		if err := tx.InsertMemory(ctx, storage.GatewayMemory{ID: id, ProjectIdent: "alpha", ServerRevision: 1, MemoryType: "user", Content: "durable explanation", CreatedAt: old, UpdatedAt: old}); err != nil {
			return err
		}
		return tx.InitializeMemoryAccess(ctx, "alpha", id, true)
	}); err != nil {
		t.Fatal(err)
	}
	handler, err := gateway.NewHandler(store, "private-prune-key")
	if err != nil {
		t.Fatal(err)
	}
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	server := httptest.NewServer(handler)
	defer server.Close()
	path, err := config.DefaultClientPath()
	if err != nil {
		t.Fatal(err)
	}
	if err = config.SaveClient(path, config.Client{GatewayEndpoint: server.URL, APIKeyEnv: "AMUX_PRUNE_KEY"}); err != nil {
		t.Fatal(err)
	}
	for _, apply := range []bool{false, true} {
		args := []string{"memory", "prune", "--project", "alpha"}
		if apply {
			args = append(args, "--apply")
		}
		output, err := runMemoryCLI(ctx, args...)
		var result memory.PruneResponse
		if err != nil || json.Unmarshal([]byte(output), &result) != nil || result.DryRun == apply || len(result.Items) != 1 || result.Items[0].ID != id {
			t.Fatalf("apply=%v result=%s error=%v", apply, output, err)
		}
		if err = store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
			_, found, err := tx.Memory(ctx, "alpha", id)
			if found == apply {
				t.Errorf("apply=%v record found=%v", apply, found)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = runMemoryCLI(ctx, "memory", "prune", "--project", "alpha", "--days", "0"); err == nil {
		t.Fatal("invalid age accepted")
	}
}
