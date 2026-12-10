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

func TestMemoryCopyCLIExplicitScopesAndPreview(t *testing.T) {
	ctx := t.Context()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_MEMORY_COPY_TEST_KEY", "memory-copy-test-key")
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "memory-copy-cli.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for _, ident := range []string{"alpha", "beta"} {
		if err = store.InsertProject(ctx, storage.Project{Ident: ident, ChannelName: ident, Kind: "adhoc"}); err != nil {
			t.Fatal(err)
		}
	}
	handler, err := gateway.NewHandler(store, "memory-copy-test-key")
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
	if err = config.SaveClient(path, config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_MEMORY_COPY_TEST_KEY"}); err != nil {
		t.Fatal(err)
	}
	body, typ := "Private copy CLI fixture", "user"
	created, err := memory.Push(ctx, store, "alpha", memory.PushSource{}, []memory.PushItem{{Content: &body, MemoryType: &typ}})
	if err != nil || len(created.Results) != 1 || created.Results[0].GatewayMemoryID == nil || created.Results[0].ServerRevision == nil {
		t.Fatalf("seed: %+v %v", created, err)
	}
	id, revision := *created.Results[0].GatewayMemoryID, *created.Results[0].ServerRevision
	base := []string{"memory", "copy", "--source-project", "alpha", "--target-project", "beta", "--base-revision", strconv.FormatInt(revision, 10)}
	run := func(dry bool, single bool) memory.CopyResponse {
		t.Helper()
		args := append([]string{}, base...)
		if dry {
			args = append(args, "--dry-run")
		}
		if single {
			args = append(args, id)
		}
		output, e := runMemoryCLI(ctx, args...)
		var result memory.CopyResponse
		if e != nil || json.Unmarshal([]byte(output), &result) != nil {
			t.Fatalf("copy output=%q err=%v", output, e)
		}
		if result.DryRun != dry || result.Count != 1 || len(result.Items) != 1 || result.Items[0].SourceID != id {
			t.Fatalf("copy result %+v", result)
		}
		if dry && (result.Items[0].GatewayMemoryID != "" || result.Items[0].ServerRevision != 0) {
			t.Fatalf("preview claims a saved target: %+v", result)
		}
		return result
	}
	run(true, true)
	first := run(false, true)
	run(true, false)
	second := run(false, false)
	if first.Items[0].GatewayMemoryID == id || second.Items[0].GatewayMemoryID == id || first.Items[0].GatewayMemoryID == second.Items[0].GatewayMemoryID {
		t.Fatalf("IDs first=%+v second=%+v", first, second)
	}
	for _, item := range []memory.CopyItem{first.Items[0], second.Items[0]} {
		record, found := moveCLIRecord(t, store, "beta", item.GatewayMemoryID)
		if !found || record.Content != body || record.ServerRevision != item.ServerRevision {
			t.Fatalf("target %+v found=%v", record, found)
		}
	}
	source, found := moveCLIRecord(t, store, "alpha", id)
	if !found || source.Content != body || source.ServerRevision != revision {
		t.Fatalf("source %+v found=%v", source, found)
	}
	if _, err = runMemoryCLI(ctx, "memory", "copy", "--source-project", "alpha", "--target-project", "beta", id); err == nil {
		t.Fatal("copy accepted missing base revision")
	}
}
