package main

import (
	"context"
	"encoding/json"
	"fmt"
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

func TestMemoryMutationPrefixesStayScopedAndUncounted(t *testing.T) {
	ctx := t.Context()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_PREFIX_KEY", "prefix-key")
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "memory.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for _, project := range []string{"alpha", "beta"} {
		if err := store.InsertProject(ctx, storage.Project{Ident: project, ChannelName: project, Kind: "adhoc"}); err != nil {
			t.Fatal(err)
		}
	}
	ids := []string{"abcd1111-0000-4000-8000-000000000001", "abcd2222-0000-4000-8000-000000000002", "beef1111-0000-4000-8000-000000000003", "f00d1111-0000-4000-8000-000000000004", "aabb1111-0000-4000-8000-000000000005"}
	revisions := map[string]int64{}
	for _, id := range ids {
		req := memory.ImportCurrentRequest{SourceNamespace: "fixture", SourceSHA256: strings.Repeat("a", 64), Memories: []memory.ImportCurrentItem{{LegacyID: id, Content: "initial", MemoryType: "user", Tags: []string{}, SourceMetadata: json.RawMessage(`{}`)}}}
		result, err := memory.ImportCurrent(ctx, store, "alpha", req)
		if err != nil || result.Results[0].Action != "created" {
			t.Fatalf("seed=%+v %v", result, err)
		}
		revisions[id] = *result.Results[0].ServerRevision
	}
	foreign := "face1111-0000-4000-8000-000000000006"
	req := memory.ImportCurrentRequest{SourceNamespace: "fixture", SourceSHA256: strings.Repeat("b", 64), Memories: []memory.ImportCurrentItem{{LegacyID: foreign, Content: "private", MemoryType: "user", Tags: []string{}, SourceMetadata: json.RawMessage(`{}`)}}}
	if result, err := memory.ImportCurrent(ctx, store, "beta", req); err != nil || result.Results[0].Action != "created" {
		t.Fatalf("foreign seed=%+v %v", result, err)
	}
	handler, err := gateway.NewHandler(store, "prefix-key")
	if err != nil {
		t.Fatal(err)
	}
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	var reads atomic.Int64
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			reads.Add(1)
		}
		handler.ServeHTTP(w, r)
	}))
	defer host.Close()
	if err := config.SaveClient(filepath.Join(home, ".amux/config.yaml"), config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_PREFIX_KEY"}); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, error) {
		t.Helper()
		return runMemoryCLI(ctx, append([]string{"memory"}, args...)...)
	}
	if _, err := run("update", "--project", "alpha", "--content", "bad", "abcd"); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("ambiguous error=%v", err)
	}
	if _, err := run("forget", "--project", "alpha", "face"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("foreign error=%v", err)
	}
	if _, err := run("update", "--project", "alpha", "--content", "bad", "abc"); err == nil {
		t.Fatal("short prefix accepted")
	}
	if out, err := run("update", "--project", "alpha", "--content", "changed", "ABCD1111"); err != nil || !strings.Contains(out, `"action":"updated"`) {
		t.Fatalf("update=%s err=%v", out, err)
	}
	if out, err := run("forget", "--project", "alpha", "ABCD2222"); err != nil || !strings.Contains(out, `"action":"tombstoned"`) {
		t.Fatalf("forget=%s err=%v", out, err)
	}
	if out, err := run("copy", "--source-project", "alpha", "--target-project", "beta", "--base-revision", strconv.FormatInt(revisions[ids[2]], 10), "BEEF"); err != nil || !strings.Contains(out, `"count":1`) {
		t.Fatalf("copy=%s err=%v", out, err)
	}
	if out, err := run("move", "--source-project", "alpha", "--target-project", "beta", "--base-revision", strconv.FormatInt(revisions[ids[3]], 10), "F00D"); err != nil || !strings.Contains(out, `"action":"moved"`) {
		t.Fatalf("move=%s err=%v", out, err)
	}
	if out, err := run("move", "--source-project", "alpha", "--target-project", "beta", "--base-revision", "999", "aabb"); err == nil {
		t.Fatalf("stale CAS accepted: %s", out)
	}
	if reads.Load() != 0 {
		t.Fatalf("mutations performed counted GET: %d", reads.Load())
	}
	if err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		for _, v := range []struct{ project, id string }{{"alpha", ids[0]}, {"alpha", ids[2]}, {"alpha", ids[4]}, {"beta", ids[3]}, {"beta", foreign}} {
			a, ok, err := tx.MemoryAccess(ctx, v.project, v.id)
			if err != nil || !ok || a.Count != 0 {
				return fmt.Errorf("access %s/%s=%+v found=%v err=%v", v.project, v.id, a, ok, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
