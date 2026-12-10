package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/storage"
)

func TestMemoryGetScopedBatchAndAccessCounts(t *testing.T) {
	ctx := t.Context()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_BATCH_GET_KEY", "fixture-key")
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
	first := "abcd1111-0000-4000-8000-000000000001"
	second := "abcd2222-0000-4000-8000-000000000002"
	unique := "beef1111-0000-4000-8000-000000000003"
	foreign := "beef2222-0000-4000-8000-000000000004"
	if err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		for _, r := range []storage.GatewayMemory{{ID: first, ProjectIdent: "alpha", ServerRevision: 1, Content: "first", MemoryType: "user", ContentHash: "a"}, {ID: second, ProjectIdent: "alpha", ServerRevision: 2, Content: "second", MemoryType: "user", ContentHash: "b"}, {ID: unique, ProjectIdent: "alpha", ServerRevision: 3, Content: "selected", MemoryType: "user", ContentHash: "c"}, {ID: foreign, ProjectIdent: "beta", ServerRevision: 1, Content: "foreign secret", MemoryType: "user", ContentHash: "d"}} {
			if err := tx.InsertMemory(ctx, r); err != nil {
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
	var mu sync.Mutex
	var requests []string
	var failRead atomic.Bool
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests = append(requests, r.URL.Path)
		mu.Unlock()
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/"+unique) && failRead.Load() {
			http.Error(w, "fixture failure", http.StatusServiceUnavailable)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	defer host.Close()
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	if err := config.SaveClient(filepath.Join(home, ".amux/config.yaml"), config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_BATCH_GET_KEY"}); err != nil {
		t.Fatal(err)
	}
	before := func() int { mu.Lock(); defer mu.Unlock(); return len(requests) }
	run := func(ids ...string) (string, error) {
		t.Helper()
		return runMemoryCLI(ctx, append([]string{"memory", "get", "--project", "alpha"}, ids...)...)
	}
	output, err := run(unique)
	var single storage.GatewayMemory
	if err != nil || json.Unmarshal([]byte(output), &single) != nil || single.ID != unique {
		t.Fatalf("exact get=%s %v", output, err)
	}
	mu.Lock()
	if len(requests) != 1 || requests[0] != "/v1/projects/alpha/memories/"+unique {
		t.Fatalf("exact fastpath requests=%v", requests)
	}
	mu.Unlock()
	output, err = run("BEEF")
	if err != nil || json.Unmarshal([]byte(output), &single) != nil || single.ID != unique {
		t.Fatalf("prefix get=%s %v", output, err)
	}
	output, err = run("abcd", "abcd1111", "deadbeef", "beef", unique)
	var items []memory.LookupResult
	if err != nil || json.Unmarshal([]byte(output), &items) != nil || len(items) != 5 || !strings.Contains(items[0].Error, "ambiguous") || items[1].Memory == nil || items[1].Memory.ID != first || items[2].Error == "" || items[3].Memory == nil || items[3].Memory.ID != unique || items[4].Memory == nil || items[4].Memory.ID != unique || strings.Contains(output, "foreign secret") {
		t.Fatalf("batch=%s %v", output, err)
	}
	count := func(project, id string) int64 {
		t.Helper()
		var value int64
		err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
			access, ok, err := tx.MemoryAccess(ctx, project, id)
			if err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf("missing record")
			}
			value = access.Count
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	if got := count("alpha", unique); got != 3 {
		t.Fatalf("unique accesses=%d, want 3", got)
	}
	if got := count("alpha", first); got != 1 {
		t.Fatalf("first accesses=%d", got)
	}
	if got := count("beta", foreign); got != 0 {
		t.Fatalf("foreign accesses=%d", got)
	}
	failRead.Store(true)
	output, err = run("beef", "abcd1111")
	items = nil
	if err == nil || json.Unmarshal([]byte(output), &items) != nil || len(items) != 2 || items[0].Error == "" || items[1].Memory == nil || items[1].Memory.ID != first {
		t.Fatalf("partial transport failure=%s %v", output, err)
	}
	failRead.Store(false)
	api, err := gatewayclient.New(host.URL, "fixture-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	global, err := memory.StoreCurrent(ctx, api, memory.GlobalScopeIdent, memory.StoreRequest{Content: "global record", MemoryType: "user"})
	if err != nil || global.GatewayMemoryID == nil {
		t.Fatalf("global seed=%+v %v", global, err)
	}
	output, err = runMemoryCLI(ctx, "memory", "get", "--scope", "global", (*global.GatewayMemoryID)[:8])
	var globalRecord storage.GatewayMemory
	if err != nil || json.Unmarshal([]byte(output), &globalRecord) != nil || globalRecord.ID != *global.GatewayMemoryID || globalRecord.ProjectIdent != memory.GlobalScopeIdent {
		t.Fatalf("global prefix=%s %v", output, err)
	}
	if got := count(memory.GlobalScopeIdent, *global.GatewayMemoryID); got != 1 {
		t.Fatalf("global accesses=%d", got)
	}
	prior := before()
	if _, err = run("abc", unique); err == nil {
		t.Fatal("accepted short prefix")
	}
	tooMany := make([]string, 101)
	for i := range tooMany {
		tooMany[i] = "abcd"
	}
	if _, err = run(tooMany...); err == nil {
		t.Fatal("accepted 101 IDs")
	}
	if before() != prior {
		t.Fatal("invalid batch made a network request")
	}
	mu.Lock()
	defer mu.Unlock()
	// IDs missing from the selected scope are looked up in other scopes, but
	// a record that was never requested is never read.
	for _, path := range requests {
		if strings.HasSuffix(path, "/"+foreign) {
			t.Fatalf("unexpected foreign read %q", path)
		}
	}
}
