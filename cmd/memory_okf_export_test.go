package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/storage"
	"github.com/urfave/cli/v3"
)

func TestMemoryOKFExportCLI(t *testing.T) {
	ctx := t.Context()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_OKF_EXPORT_KEY", "fixture-key")
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "export.sqlite"))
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
	if err = config.SaveClient(path, config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_OKF_EXPORT_KEY"}); err != nil {
		t.Fatal(err)
	}
	body, typ := "plain export CLI note", "user"
	created, err := memory.Push(ctx, store, "alpha", memory.PushSource{}, []memory.PushItem{{Content: &body, MemoryType: &typ}})
	if err != nil {
		t.Fatal(err)
	}
	id := *created.Results[0].GatewayMemoryID
	root := t.TempDir()
	run := func(dry bool) (memory.OKFExportResult, error) {
		t.Helper()
		var out bytes.Buffer
		app := &cli.Command{Name: "amux", Writer: &out, Commands: []*cli.Command{memoryOKFExportCommand()}}
		args := []string{"amux", "export", "--project", "alpha", "--root", root, "--id", id}
		if dry {
			args = append(args, "--dry-run")
		}
		args = append(args, "bundle")
		err := app.Run(ctx, args)
		var result memory.OKFExportResult
		if err == nil {
			if err = json.Unmarshal(out.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
		}
		return result, err
	}
	preview, err := run(true)
	if err != nil || !preview.DryRun || len(preview.Items) != 1 || !preview.Items[0].ProjectedPlain {
		t.Fatalf("preview %+v %v", preview, err)
	}
	if _, err = os.Stat(filepath.Join(root, "bundle")); !os.IsNotExist(err) {
		t.Fatalf("preview wrote files: %v", err)
	}
	result, err := run(false)
	if err != nil || len(result.Items) != 1 {
		t.Fatalf("export %+v %v", result, err)
	}
	data, err := os.ReadFile(filepath.Join(root, "bundle", filepath.FromSlash(result.Items[0].Path)))
	if err != nil || !bytes.Contains(data, []byte(body)) {
		t.Fatalf("data=%q error=%v", data, err)
	}
	if _, err = run(true); err == nil {
		t.Fatal("preview accepted existing files")
	}
}
