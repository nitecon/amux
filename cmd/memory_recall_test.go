package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	"github.com/nitecon/amux/storage"
)

func TestMemoryRecallAndListPrivateGateway(t *testing.T) {
	ctx := t.Context()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_RECALL_KEY", "fixture-key")
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for _, project := range []string{"alpha", "beta"} {
		if err := store.InsertProject(ctx, storage.Project{Ident: project, ChannelName: project, Kind: "adhoc"}); err != nil {
			t.Fatal(err)
		}
	}
	ids := make([]string, 12)
	if err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		for i := range ids {
			ids[i] = fmt.Sprintf("00000000-0000-4000-8000-%012d", i+1)
			r := storage.GatewayMemory{ID: ids[i], ProjectIdent: "alpha", ServerRevision: int64(i + 1), Content: "fixture", MemoryType: "user", Tags: []string{"one", "two"}, ContentHash: fmt.Sprint(i), UpdatedAt: int64(i)}
			if err := tx.InsertMemory(ctx, r); err != nil {
				return err
			}
		}
		return tx.InsertMemory(ctx, storage.GatewayMemory{ID: "ffffffff-0000-4000-8000-000000000001", ProjectIdent: "beta", ServerRevision: 1, Content: "foreign", MemoryType: "user", ContentHash: "foreign", UpdatedAt: 100})
	}); err != nil {
		t.Fatal(err)
	}
	handler, err := gateway.NewHandler(store, "fixture-key")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	if err := config.SaveClient(filepath.Join(home, ".amux/config.yaml"), config.Client{GatewayEndpoint: server.URL, APIKeyEnv: "AMUX_RECALL_KEY"}); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) []storage.GatewayMemory {
		t.Helper()
		out, err := runMemoryCLI(ctx, args...)
		var records []storage.GatewayMemory
		if err != nil || json.Unmarshal([]byte(out), &records) != nil {
			t.Fatalf("%v: %s %v", args, out, err)
		}
		return records
	}
	if got := run("memory", "recall", "--project", "alpha", "--tags", "one, two", "--memory-type", "user"); len(got) != 10 || got[0].ID != ids[11] {
		t.Fatalf("recall=%+v", got)
	}
	if got := run("memory", "list", "--project", "alpha"); len(got) != 12 {
		t.Fatalf("list=%+v", got)
	}
	if got := run("memory", "list", "--project", "alpha", "--tags", "one,missing"); len(got) != 0 {
		t.Fatalf("filter=%+v", got)
	}
	if _, err := runMemoryCLI(ctx, "memory", "recall"); err == nil {
		t.Fatal("expected explicit scope")
	}
	if err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		for _, id := range ids {
			a, ok, err := tx.MemoryAccess(ctx, "alpha", id)
			if err != nil {
				return err
			}
			if ok && a.Count != 0 {
				return fmt.Errorf("access count for %s: %d", id, a.Count)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
