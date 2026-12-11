package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/storage"
)

func TestMemoryOKFImportCLIUsesReceiptAndExplicitApply(t *testing.T) {
	ctx := t.Context()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_OKF_IMPORT_KEY", "fixture-key")
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "okf-import.sqlite"))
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
	if err = config.SaveClient(path, config.Client{GatewayEndpoint: server.URL, APIKeyEnv: "AMUX_OKF_IMPORT_KEY"}); err != nil {
		t.Fatal(err)
	}
	client, err := gatewayclient.New(server.URL, "fixture-key", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	body, typ := "plain CLI source", "user"
	created, err := memory.Push(ctx, store, "alpha", memory.PushSource{}, []memory.PushItem{{Content: &body, MemoryType: &typ}})
	if err != nil {
		t.Fatal(err)
	}
	id := *created.Results[0].GatewayMemoryID
	root := t.TempDir()
	receipt, err := memory.ExportCurrentOKF(ctx, client, "alpha", root, "bundle", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	receiptJSON, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(root, "receipt.json"), receiptJSON, 0600); err != nil {
		t.Fatal(err)
	}
	docPath := filepath.Join(root, "bundle", "memories", id+".md")
	doc, err := os.ReadFile(docPath)
	if err != nil {
		t.Fatal(err)
	}
	doc = []byte(strings.Replace(string(doc), "\n---\n"+body, "\n---\nupdated CLI body", 1))
	if err = os.WriteFile(docPath, doc, 0600); err != nil {
		t.Fatal(err)
	}
	run := func(apply bool) (memory.OKFImportResult, error) {
		t.Helper()
		var out bytes.Buffer
		app := newCommand()
		app.Writer = &out
		args := []string{"amux", "memory", "okf", "import", "--project", "alpha", "--root", root, "--baselines", "receipt.json"}
		if apply {
			args = append(args, "--apply")
		}
		args = append(args, "bundle")
		err := app.Run(ctx, args)
		var result memory.OKFImportResult
		if err == nil {
			if e := json.Unmarshal(out.Bytes(), &result); e != nil {
				t.Fatal(e)
			}
		}
		return result, err
	}
	preview, err := run(false)
	if err != nil || !preview.DryRun || len(preview.Items) != 1 {
		t.Fatalf("preview %+v %v", preview, err)
	}
	before, _ := moveCLIRecord(t, store, "alpha", id)
	if before.Content != body {
		t.Fatal("preview wrote record")
	}
	result, err := run(true)
	if err != nil || result.DryRun || result.Items[0].Action != "updated" {
		t.Fatalf("apply %+v %v", result, err)
	}
	after, _ := moveCLIRecord(t, store, "alpha", id)
	if after.Content != "updated CLI body" {
		t.Fatalf("record content=%q", after.Content)
	}
	if _, err = run(true); err == nil {
		t.Fatal("stale receipt accepted")
	}
}
