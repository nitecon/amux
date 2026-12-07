package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/storage"
	"github.com/urfave/cli/v3"
)

func TestMemoryOKFPutCLIUsesGatewaySnapshot(t *testing.T) {
	ctx := t.Context()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_OKF_PUT_KEY", "fixture-key")
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "okf.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for _, id := range []string{"alpha", "beta"} {
		if err = store.InsertProject(ctx, storage.Project{Ident: id, ChannelName: id, Kind: "adhoc"}); err != nil {
			t.Fatal(err)
		}
	}
	handler, err := gateway.NewHandler(store, "fixture-key")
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
	if err = config.SaveClient(path, config.Client{GatewayEndpoint: server.URL, APIKeyEnv: "AMUX_OKF_PUT_KEY"}); err != nil {
		t.Fatal(err)
	}
	body, typ := "old body", "user"
	created, err := memory.Push(ctx, store, "alpha", memory.PushSource{}, []memory.PushItem{{Content: &body, MemoryType: &typ}})
	if err != nil {
		t.Fatal(err)
	}
	copy, err := memory.Copy(ctx, store, "alpha", memory.CopyRequest{GatewayMemoryID: *created.Results[0].GatewayMemoryID, TargetProject: "beta", BaseRevision: *created.Results[0].ServerRevision})
	if err != nil {
		t.Fatal(err)
	}
	id := copy.Items[0].GatewayMemoryID
	run := func(dry bool) (memory.OKFPutResult, error) {
		t.Helper()
		var stdout bytes.Buffer
		app := &cli.Command{Name: "amux", Writer: &stdout, Reader: strings.NewReader("---\ntype: Decision\ntitle: Edited\n---\ncurrent body\n"), Commands: []*cli.Command{memoryOKFPutCommand()}}
		args := []string{"amux", "put", "--project", "beta", "--expect-revision", "1"}
		if dry {
			args = append(args, "--dry-run")
		}
		args = append(args, id)
		err := app.Run(ctx, args)
		var result memory.OKFPutResult
		if err == nil {
			if err = json.Unmarshal(stdout.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
		}
		return result, err
	}
	preview, err := run(true)
	if err != nil || !preview.DryRun || !preview.Changed {
		t.Fatalf("preview %+v %v", preview, err)
	}
	before, found := moveCLIRecord(t, store, "beta", id)
	if !found || before.Content != body {
		t.Fatalf("preview changed record %+v", before)
	}
	result, err := run(false)
	if err != nil || !result.Changed || result.SemanticRevision != 2 {
		t.Fatalf("put %+v %v", result, err)
	}
	after, found := moveCLIRecord(t, store, "beta", id)
	if !found || after.Content != "current body\n" {
		t.Fatalf("updated %+v", after)
	}
	if _, err = run(false); err == nil {
		t.Fatal("stale semantic revision accepted")
	}
}

func TestMemoryOKFPutNewAndPlainCLI(t *testing.T) {
	ctx := t.Context()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_OKF_CREATE_KEY", "fixture-key")
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "okf-create.sqlite"))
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
	server := httptest.NewServer(handler)
	defer server.Close()
	path, err := config.DefaultClientPath()
	if err != nil {
		t.Fatal(err)
	}
	if err = config.SaveClient(path, config.Client{GatewayEndpoint: server.URL, APIKeyEnv: "AMUX_OKF_CREATE_KEY"}); err != nil {
		t.Fatal(err)
	}
	document := "---\ntype: Decision\ntitle: New\n---\nnew content\n"
	run := func(target string, dry bool) (memory.OKFPutResult, error) {
		t.Helper()
		app := newCommand()
		var output bytes.Buffer
		app.Writer = &output
		app.Reader = strings.NewReader(document)
		args := []string{"amux", "memory", "okf", "put", "--project", "alpha"}
		if dry {
			args = append(args, "--dry-run")
		}
		args = append(args, target)
		e := app.Run(ctx, args)
		var result memory.OKFPutResult
		if e == nil {
			if e = json.Unmarshal(output.Bytes(), &result); e != nil {
				t.Fatal(e)
			}
		}
		return result, e
	}
	preview, err := run("new", true)
	if err != nil || !preview.Created || preview.GatewayMemoryID != "" {
		t.Fatalf("preview %+v %v", preview, err)
	}
	created, err := run("new", false)
	if err != nil || !created.Created || created.GatewayMemoryID == "" {
		t.Fatalf("created %+v %v", created, err)
	}
	old, typ := "plain record", "user"
	plain, err := memory.Push(ctx, store, "alpha", memory.PushSource{}, []memory.PushItem{{Content: &old, MemoryType: &typ}})
	if err != nil {
		t.Fatal(err)
	}
	id := *plain.Results[0].GatewayMemoryID
	boot, err := run(id, false)
	if err != nil || boot.Created || boot.GatewayMemoryID != id {
		t.Fatalf("bootstrap %+v %v", boot, err)
	}
	record, found := moveCLIRecord(t, store, "alpha", id)
	if !found || record.Content != "new content\n" || len(record.OKF) == 0 {
		t.Fatalf("record %+v", record)
	}
}
