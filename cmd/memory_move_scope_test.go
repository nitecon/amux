package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/storage"
)

func TestMemoryMoveScopeCLIRequiresExplicitAllAndPreviews(t *testing.T) {
	ctx := t.Context()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_MOVE_SCOPE_KEY", "test-key")
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "scope.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for _, p := range []string{"alpha", "beta"} {
		if err := store.InsertProject(ctx, storage.Project{Ident: p, ChannelName: p, Kind: "adhoc"}); err != nil {
			t.Fatal(err)
		}
	}
	seed := func(body string) *memory.PushResponse {
		t.Helper()
		typ := "user"
		result, err := memory.Push(ctx, store, "alpha", memory.PushSource{}, []memory.PushItem{{Content: &body, MemoryType: &typ}})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	first, second := seed("one"), seed("two")
	base := second.ServerRevision
	handler, err := gateway.NewHandler(store, "test-key")
	if err != nil {
		t.Fatal(err)
	}
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	var calls atomic.Int64
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); handler.ServeHTTP(w, r) }))
	defer host.Close()
	if err := config.SaveClient(filepath.Join(home, ".amux/config.yaml"), config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_MOVE_SCOPE_KEY"}); err != nil {
		t.Fatal(err)
	}
	run := func(extra ...string) (string, error) {
		t.Helper()
		args := []string{"memory", "move", "--source-project", "alpha", "--target-project", "beta", "--base-revision", strconv.FormatInt(base, 10)}
		return runMemoryCLI(ctx, append(args, extra...)...)
	}
	for _, bad := range [][]string{nil, {"--apply"}, {"--all", *first.Results[0].GatewayMemoryID}, {"--apply", *first.Results[0].GatewayMemoryID}} {
		if _, err := run(bad...); err == nil {
			t.Fatalf("accepted %v", bad)
		}
	}
	if calls.Load() != 0 {
		t.Fatal("invalid CLI contacted gateway")
	}
	output, err := run("--all")
	var result memory.MoveScopeResponse
	if err != nil || json.Unmarshal([]byte(output), &result) != nil || !result.DryRun || result.Count != 2 || result.SourceRevision != base {
		t.Fatalf("preview=%s err=%v", output, err)
	}
	for _, id := range []string{*first.Results[0].GatewayMemoryID, *second.Results[0].GatewayMemoryID} {
		if _, found := moveCLIRecord(t, store, "alpha", id); !found {
			t.Fatal("preview moved data")
		}
	}
	_ = seed("later")
	if output, err = run("--all", "--apply"); err == nil {
		t.Fatalf("stale source clock accepted: %s", output)
	}
	base++
	output, err = run("--all", "--apply")
	result = memory.MoveScopeResponse{}
	if err != nil || json.Unmarshal([]byte(output), &result) != nil || result.DryRun || result.Count != 3 || result.SourceProject != "alpha" || result.ProjectIdent != "beta" {
		t.Fatalf("apply=%s err=%v", output, err)
	}
	for _, item := range result.Items {
		if _, found := moveCLIRecord(t, store, "beta", item.GatewayMemoryID); !found {
			t.Fatalf("missing target %s", item.GatewayMemoryID)
		}
		if _, found := moveCLIRecord(t, store, "alpha", item.GatewayMemoryID); found {
			t.Fatalf("source retained %s", item.GatewayMemoryID)
		}
	}
	response, err := http.Post(host.URL+"/v1/projects/alpha/memories/move", "application/json", strings.NewReader(`{"target_project":"beta","base_scope_revision":0}`))
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status=%d", response.StatusCode)
	}
}
