package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	"github.com/nitecon/amux/storage"
)

func TestMemoryCommandsResolveProjectWithoutFlag(t *testing.T) {
	ctx := t.Context()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_GATEWAY_PROJECT", "")
	t.Setenv("AMUX_RESOLVE_KEY", "fixture-key")
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	const own, foreign = "aaaa1111-0000-4000-8000-000000000001", "bbbb2222-0000-4000-8000-000000000002"
	for _, project := range []string{"alpha", "beta"} {
		if err := store.InsertProject(ctx, storage.Project{Ident: project, ChannelName: project, Kind: "adhoc"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		for _, record := range []storage.GatewayMemory{
			{ID: own, ProjectIdent: "alpha", ServerRevision: 1, Content: "alpha note", MemoryType: "user", ContentHash: "a"},
			{ID: foreign, ProjectIdent: "beta", ServerRevision: 1, Content: "beta note", MemoryType: "user", ContentHash: "b"},
		} {
			if err := tx.InsertMemory(ctx, record); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	handler, err := gateway.NewHandler(store, "fixture-key")
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(handler)
	defer host.Close()
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	checkout, unrelated := filepath.Join(home, "src", "renamed"), filepath.Join(home, "elsewhere")
	for _, directory := range []string{checkout, unrelated} {
		if err := os.MkdirAll(directory, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := config.SaveClient(filepath.Join(home, ".amux/config.yaml"), config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_RESOLVE_KEY", Projects: map[string]string{"alpha": checkout}}); err != nil {
		t.Fatal(err)
	}
	list := func(args ...string) (string, error) {
		return runMemoryCLI(ctx, append([]string{"memory", "list"}, args...)...)
	}

	t.Chdir(unrelated)
	output, err := list()
	if err == nil || output != "" {
		t.Fatalf("unrelated directory output=%q err=%v", output, err)
	}
	for _, way := range []string{"--project", "AMUX_GATEWAY_PROJECT", "checkout"} {
		if !strings.Contains(err.Error(), way) {
			t.Fatalf("error %q does not name %s", err, way)
		}
	}
	t.Setenv("AMUX_GATEWAY_PROJECT", "beta")
	if output, err = list(); err != nil || !strings.Contains(output, "beta note") || strings.Contains(output, "alpha note") {
		t.Fatalf("bound worker output=%q err=%v", output, err)
	}
	if output, err = list("--project", "alpha"); err != nil || !strings.Contains(output, "alpha note") {
		t.Fatalf("explicit project output=%q err=%v", output, err)
	}
	if output, err = list("--scope", "global", "--project", "alpha"); err == nil {
		t.Fatalf("global scope accepted a project: %q", output)
	}
	t.Setenv("AMUX_GATEWAY_PROJECT", "")
	t.Chdir(checkout)
	if output, err = list(); err != nil || !strings.Contains(output, "alpha note") || strings.Contains(output, "beta note") {
		t.Fatalf("checkout output=%q err=%v", output, err)
	}

	// Without a scope flag, get finds a record in any readable scope.
	var record storage.GatewayMemory
	for _, id := range []string{foreign, "bbbb"} {
		output, err = runMemoryCLI(ctx, "memory", "get", id)
		if err != nil || json.Unmarshal([]byte(output), &record) != nil || record.ID != foreign || record.ProjectIdent != "beta" {
			t.Fatalf("get %s output=%q err=%v", id, output, err)
		}
	}
	// A wrong explicit project still finds a full ID or unique prefix.
	for _, id := range []string{foreign, "bbbb"} {
		output, err = runMemoryCLI(ctx, "memory", "get", "--project", "alpha", id)
		if err != nil || json.Unmarshal([]byte(output), &record) != nil || record.ID != foreign || record.ProjectIdent != "beta" {
			t.Fatalf("get --project alpha %s output=%q err=%v", id, output, err)
		}
	}
	if output, err = runMemoryCLI(ctx, "memory", "get", "--project", "alpha", "cccc3333-0000-4000-8000-000000000003"); err == nil || output != "" {
		t.Fatalf("missing scoped ID output=%q err=%v", output, err)
	}
	if output, err = runMemoryCLI(ctx, "memory", "get", "cccc3333-0000-4000-8000-000000000003"); err == nil || output != "" {
		t.Fatalf("missing ID output=%q err=%v", output, err)
	}
}
