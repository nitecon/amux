package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/storage"
)

func TestMemoryEnrichCLIPreviewAndApply(t *testing.T) {
	ctx := t.Context()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_MEMORY_ENRICH_TEST_KEY", "fixture-key")
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "memory.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err = store.InsertProject(ctx, storage.Project{Ident: "alpha", ChannelName: "alpha", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	handler, err := gateway.NewHandler(store, "fixture-key")
	if err != nil {
		t.Fatal(err)
	}
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	host := httptest.NewServer(handler)
	defer host.Close()
	path, err := config.DefaultClientPath()
	if err != nil {
		t.Fatal(err)
	}
	if err = config.SaveClient(path, config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_MEMORY_ENRICH_TEST_KEY"}); err != nil {
		t.Fatal(err)
	}
	created, err := memory.CreateOrBootstrapOKF(ctx, store, "alpha", memory.OKFCreateRequest{Document: "---\ntype: Decision\n---\nUseful headline: The supported explanation\n"})
	if err != nil {
		t.Fatal(err)
	}
	run := func(apply bool) memory.EnrichResult {
		t.Helper()
		args := []string{"memory", "enrich", "--project", "alpha"}
		if apply {
			args = append(args, "--apply")
		}
		args = append(args, created.GatewayMemoryID)
		output, err := runMemoryCLI(ctx, args...)
		var result memory.EnrichResult
		if err != nil || json.Unmarshal([]byte(output), &result) != nil {
			t.Fatalf("output=%q err=%v", output, err)
		}
		return result
	}
	before, _ := moveCLIRecord(t, store, "alpha", created.GatewayMemoryID)
	preview := run(false)
	after, _ := moveCLIRecord(t, store, "alpha", created.GatewayMemoryID)
	if !preview.DryRun || len(preview.Items) != 1 || preview.Items[0].Action != "would_enrich" || after.ServerRevision != before.ServerRevision {
		t.Fatalf("preview %+v", preview)
	}
	applied := run(true)
	if applied.DryRun || len(applied.Items) != 1 || applied.Items[0].Action != "enriched" {
		t.Fatalf("apply %+v", applied)
	}
	if _, err = runMemoryCLI(ctx, "memory", "enrich", created.GatewayMemoryID); err == nil {
		t.Fatal("missing scope accepted")
	}
}
