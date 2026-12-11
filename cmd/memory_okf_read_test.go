package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	"github.com/nitecon/amux/storage"
)

func TestMemoryOKFCurrentBundleCLIUsesExplicitScope(t *testing.T) {
	ctx := t.Context()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_OKF_KEY", "fixture-key")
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
	id := "aaaaaaaa-0000-4000-8000-000000000001"
	structuredID := "bbbbbbbb-0000-4000-8000-000000000002"
	hash := strings.Repeat("a", 64)
	document := "---\ntype: Decision\ntitle: CLI fixture\nstatus: stable\nx-opaque: {n: 9007199254740993}\n---\nbody\n"
	envelope, err := json.Marshal(map[string]any{"version": 1, "format": "okf-markdown", "revision": 1, "semantic_hash": hash, "document": document})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		if err := tx.InsertMemory(ctx, storage.GatewayMemory{ID: id, ProjectIdent: "alpha", ServerRevision: 1, Content: "plain", MemoryType: "user", ContentHash: "fixture"}); err != nil {
			return err
		}
		return tx.InsertMemory(ctx, storage.GatewayMemory{ID: structuredID, ProjectIdent: "alpha", ServerRevision: 2, Content: "body", MemoryType: "user", ContentHash: "fixture2", ConceptHash: &hash, OKF: envelope})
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
	if err := config.SaveClient(filepath.Join(home, ".amux/config.yaml"), config.Client{GatewayEndpoint: server.URL, APIKeyEnv: "AMUX_OKF_KEY"}); err != nil {
		t.Fatal(err)
	}
	out, err := runMemoryCLI(ctx, "memory", "okf", "list", "okf+memory://project/alpha/", "/memories/")
	if err != nil || !strings.Contains(out, id) {
		t.Fatalf("list=%q err=%v", out, err)
	}
	for _, args := range [][]string{{"memory", "okf", "get", "--project", "alpha", "bbbbbbbb"}, {"memory", "okf", "read", "okf+memory://project/alpha/", "/memories/" + structuredID + ".md"}} {
		out, err := runMemoryCLI(ctx, args...)
		if err != nil || out != document {
			t.Fatalf("%v: %q %v", args, out, err)
		}
	}
	out, err = runMemoryCLI(ctx, "memory", "okf", "index", "okf+memory://project/alpha/")
	if err != nil || !strings.Contains(out, "CLI fixture") || !strings.Contains(out, structuredID) {
		t.Fatalf("index=%q err=%v", out, err)
	}
	out, err = runMemoryCLI(ctx, "memory", "okf", "list", "okf+memory://project/beta/", "/memories/")
	if err != nil || strings.Contains(out, id) {
		t.Fatalf("foreign list=%q err=%v", out, err)
	}
	for _, args := range [][]string{{"memory", "okf", "get", "--project", "alpha", id}, {"memory", "okf", "read", "okf+memory://project/alpha/", "/log.md"}, {"memory", "okf", "index", "okf+memory://unscoped/"}, {"memory", "okf", "graph", "--project", "alpha", "--direction", "sideways", id}} {
		if out, err := runMemoryCLI(ctx, args...); err == nil {
			t.Fatalf("unexpected success %v: %s", args, out)
		}
	}
}
