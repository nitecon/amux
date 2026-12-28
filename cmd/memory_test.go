package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/storage"
	"github.com/urfave/cli/v3"
)

func TestMemoryModelCommands(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	ctx := context.Background()

	t.Run("help", func(t *testing.T) {
		var output bytes.Buffer
		command := newCommand()
		command.Writer = &output
		command.ErrWriter = &bytes.Buffer{}
		if err := command.Run(ctx, []string{"amux", "memory", "models", "--help"}); err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"install", "check", "Download and verify pinned memory inference assets"} {
			if !strings.Contains(output.String(), want) {
				t.Fatalf("help missing %q: %s", want, output.String())
			}
		}
	})

	t.Run("rejects arguments", func(t *testing.T) {
		for _, subcommand := range []string{"install", "check"} {
			command := newCommand()
			command.Writer = &bytes.Buffer{}
			command.ErrWriter = &bytes.Buffer{}
			args := []string{"amux", "memory", "models", subcommand, "unexpected"}
			if err := command.Run(ctx, args); err == nil {
				t.Fatalf("%s accepted extra arguments", subcommand)
			}
		}
	})

	t.Run("check reports missing local assets without downloading", func(t *testing.T) {
		var output bytes.Buffer
		command := newCommand()
		command.Writer = &output
		command.ErrWriter = &bytes.Buffer{}
		err := command.Run(ctx, []string{"amux", "memory", "models", "check"})
		if err == nil || !strings.Contains(err.Error(), "inference asset") {
			t.Fatalf("check error = %v, want missing local inference asset", err)
		}
		if strings.Contains(output.String(), "ready") {
			t.Fatalf("check reported readiness without assets: %q", output.String())
		}
	})
}

func TestMemoryContextUsesSharedRetrievalAndPropagatesErrors(t *testing.T) {
	t.Setenv("AMUX_GATEWAY_PROJECT", "")
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_CONTEXT_KEY", "context-key")
	var calls int
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer context-key" {
			t.Errorf("request %s auth=%q", r.Method, r.Header.Get("Authorization"))
		}
		var request memory.RetrievalRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}
		if request.Query == "fail" {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"code":"memory_search_unavailable"}`))
			return
		}
		if r.URL.Path == "/v1/projects/demo/memories/search" {
			if request.Query != "context query" || request.Limit != 7 || request.ConceptType != "Guide" || request.Tag != "exact" || request.Rerank == nil || *request.Rerank {
				t.Errorf("request=%+v", request)
			}
			_, _ = w.Write([]byte(`{"project_ident":"demo","results":[{"memory":{"project_ident":"demo","content":"local"}},{"memory":{"project_ident":"__global__","content":"global"}},{"memory":{"project_ident":"elsewhere","content":"prior"}}]}`))
			return
		}
		if r.URL.Path == "/v1/projects/__global__/memories/search" {
			_, _ = w.Write([]byte(`{"project_ident":"__global__","results":[{"memory":{"project_ident":"__global__","content":"global"}}]}`))
			return
		}
		t.Errorf("unexpected path %s", r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer host.Close()
	path, err := config.DefaultClientPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := config.SaveClient(path, config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_CONTEXT_KEY"}); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, error) {
		t.Helper()
		var out bytes.Buffer
		command := &cli.Command{Name: "memory", Writer: &out, ErrWriter: &bytes.Buffer{}, Commands: []*cli.Command{memoryContextCommand()}}
		err := command.Run(t.Context(), append([]string{"memory", "context"}, args...))
		return out.String(), err
	}
	out, err := run("--project", "demo", "--limit", "7", "--concept-type", "Guide", "--tag", "exact", "--rerank=false", "context query")
	want := "[bound project: demo] local\n[global: __global__] global\n[prior art: elsewhere] prior\n"
	if err != nil || out != want {
		t.Fatalf("context=%q err=%v", out, err)
	}
	out, err = run("--scope", "global", "query")
	if err != nil || out != "[global: __global__] global\n" {
		t.Fatalf("global=%q err=%v", out, err)
	}
	out, err = run("--project", "demo", "fail")
	if !errors.Is(err, memory.ErrSearchUnavailable) || out != "" {
		t.Fatalf("failure=%q err=%v", out, err)
	}
	before := calls
	for _, args := range [][]string{{"--project", "demo", "--limit", "101", "query"}, {"--project", "demo"}, {"query"}} {
		if out, err := run(args...); err == nil || out != "" {
			t.Fatalf("invalid %v=%q %v", args, out, err)
		}
	}
	if calls != before {
		t.Fatalf("invalid requests reached gateway: %d -> %d", before, calls)
	}
}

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

func TestMemoryForgetQueryPreviewAndReviewedApply(t *testing.T) {
	for _, conflict := range []bool{false, true} {
		t.Run(fmt.Sprintf("conflict_%v", conflict), func(t *testing.T) {
			ctx := t.Context()
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			t.Setenv("AMUX_FORGET_QUERY_KEY", "fixture-key")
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
			var records []storage.GatewayMemory
			for _, body := range []string{"review one", "review two"} {
				typ := "user"
				created, err := memory.Push(ctx, store, "alpha", memory.PushSource{}, []memory.PushItem{{Content: &body, MemoryType: &typ}})
				if err != nil {
					t.Fatal(err)
				}
				if err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
					record, found, e := tx.Memory(ctx, "alpha", *created.Results[0].GatewayMemoryID)
					if e != nil || !found {
						return fmt.Errorf("record found=%v err=%v", found, e)
					}
					records = append(records, record)
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			handler, err := gateway.NewHandler(store, "fixture-key")
			if err != nil {
				t.Fatal(err)
			}
			defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
			var searches atomic.Int64
			var pushes atomic.Int64
			host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v1/projects/alpha/memories/search" {
					searches.Add(1)
					var req memory.RetrievalRequest
					if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Query != "needle" || req.OnlyProject != "alpha" || req.Limit != 5 {
						t.Errorf("search request=%+v err=%v", req, err)
						http.Error(w, "bad search", 400)
						return
					}
					response := memory.RetrievalResponse{ProjectIdent: "alpha"}
					for _, record := range records {
						response.Results = append(response.Results, memory.RetrievalResult{Memory: record, Score: 0.5})
					}
					_ = json.NewEncoder(w).Encode(response)
					return
				}
				if strings.HasSuffix(r.URL.Path, "/memories/push") {
					pushes.Add(1)
				}
				handler.ServeHTTP(w, r)
			}))
			defer host.Close()
			if err := config.SaveClient(filepath.Join(home, ".amux/config.yaml"), config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_FORGET_QUERY_KEY"}); err != nil {
				t.Fatal(err)
			}
			run := func(args ...string) (string, error) {
				t.Helper()
				return runMemoryCLI(ctx, append([]string{"memory", "forget", "--project", "alpha"}, args...)...)
			}
			for _, args := range [][]string{{"--query", "q", "--apply"}, {"--plan-file", "unused"}, {"--query", "q", "an-id"}, {"--apply"}} {
				if _, err := run(args...); err == nil {
					t.Fatalf("accepted %v", args)
				}
			}
			if searches.Load() != 0 || pushes.Load() != 0 {
				t.Fatal("invalid invocation contacted gateway")
			}
			output, err := run("--query", "needle")
			if err != nil {
				t.Fatalf("preview=%s err=%v", output, err)
			}
			var plan memory.ForgetQueryPlan
			if err := json.Unmarshal([]byte(output), &plan); err != nil || len(plan.Items) != 2 {
				t.Fatalf("plan=%s err=%v", output, err)
			}
			planPath := filepath.Join(t.TempDir(), "plan.json")
			if err := os.WriteFile(planPath, []byte(output), 0600); err != nil {
				t.Fatal(err)
			}
			link := filepath.Join(t.TempDir(), "plan-link.json")
			if err := os.Symlink(planPath, link); err == nil {
				if _, err := run("--plan-file", link, "--apply"); err == nil {
					t.Fatal("accepted symlink plan")
				}
				if searches.Load() != 1 || pushes.Load() != 0 {
					t.Fatal("invalid plan contacted gateway")
				}
			}
			// A later matching record is not part of the saved plan.
			body, typ := "new matching record", "user"
			extra, err := memory.Push(ctx, store, "alpha", memory.PushSource{}, []memory.PushItem{{Content: &body, MemoryType: &typ}})
			if err != nil {
				t.Fatal(err)
			}
			if conflict {
				changed := "changed after preview"
				base := records[1].ServerRevision
				res, err := memory.Push(ctx, store, "alpha", memory.PushSource{}, []memory.PushItem{{GatewayMemoryID: &records[1].ID, BaseRevision: &base, Content: &changed}})
				if err != nil || res.Results[0].Action != "updated" {
					t.Fatalf("change=%+v %v", res, err)
				}
			}
			resultJSON, err := run("--plan-file", planPath, "--apply")
			var result memory.ForgetQueryResult
			if json.Unmarshal([]byte(resultJSON), &result) != nil || len(result.Items) != 2 || result.Items[0].Action != "deleted" {
				t.Fatalf("apply=%s err=%v", resultJSON, err)
			}
			if conflict {
				if err == nil || result.Items[1].Action != "conflict" {
					t.Fatalf("conflict result=%s err=%v", resultJSON, err)
				}
			} else if err != nil || result.Items[1].Action != "deleted" {
				t.Fatalf("success result=%s err=%v", resultJSON, err)
			}
			if searches.Load() != 1 || pushes.Load() != 2 {
				t.Fatalf("searches=%d pushes=%d", searches.Load(), pushes.Load())
			}
			if err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
				_, found, e := tx.Memory(ctx, "alpha", *extra.Results[0].GatewayMemoryID)
				if e != nil || !found {
					return fmt.Errorf("new record was deleted: %v", e)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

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

func TestMemoryMoveCLIUsesStableIDRevisionAndExplicitScopes(t *testing.T) {
	ctx := t.Context()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_MEMORY_MOVE_TEST_KEY", "memory-move-test-key")
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "memory-move-cli.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for _, ident := range []string{"alpha", "beta"} {
		if err := store.InsertProject(ctx, storage.Project{Ident: ident, ChannelName: ident, Kind: "adhoc"}); err != nil {
			t.Fatal(err)
		}
	}
	handler, err := gateway.NewHandler(store, "memory-move-test-key")
	if err != nil {
		t.Fatal(err)
	}
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	host := httptest.NewServer(handler)
	defer host.Close()
	configPath, err := config.DefaultClientPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := config.SaveClient(configPath, config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_MEMORY_MOVE_TEST_KEY"}); err != nil {
		t.Fatal(err)
	}
	content, memoryType := "move from the CLI", "user"
	created, err := memory.Push(ctx, store, "alpha", memory.PushSource{}, []memory.PushItem{{Content: &content, MemoryType: &memoryType}})
	if err != nil || len(created.Results) != 1 || created.Results[0].GatewayMemoryID == nil || created.Results[0].ServerRevision == nil {
		t.Fatalf("create record: %+v %v", created, err)
	}
	id, revision := *created.Results[0].GatewayMemoryID, *created.Results[0].ServerRevision
	args := []string{"memory", "move", "--source-project", "alpha", "--target-project", "beta", "--base-revision", strconv.FormatInt(revision, 10), id}
	output, err := runMemoryCLI(ctx, args...)
	var response memory.MoveResponse
	if err != nil || json.Unmarshal([]byte(output), &response) != nil || response.Action != "moved" || response.GatewayMemoryID != id || response.SourceProject != "alpha" || response.ProjectIdent != "beta" {
		t.Fatalf("move JSON=%q response=%+v err=%v", output, response, err)
	}
	output, err = runMemoryCLI(ctx, args...)
	if err != nil || json.Unmarshal([]byte(output), &response) != nil || response.Action != "already_moved" {
		t.Fatalf("idempotent move JSON=%q response=%+v err=%v", output, response, err)
	}
	if _, found := moveCLIRecord(t, store, "alpha", id); found {
		t.Fatal("CLI move left source membership")
	}
	if record, found := moveCLIRecord(t, store, "beta", id); !found || record.ID != id || record.Content != content {
		t.Fatalf("CLI target record=%+v found=%v", record, found)
	}
	if _, err := runMemoryCLI(ctx, "memory", "move", "--source-project", "alpha", "--target-project", "beta", id); err == nil {
		t.Fatal("move accepted a missing base revision")
	}
}

func moveCLIRecord(t *testing.T, store *storage.Store, project, id string) (storage.GatewayMemory, bool) {
	t.Helper()
	var record storage.GatewayMemory
	var found bool
	if err := store.WithGatewayMemoryTx(t.Context(), func(tx *storage.GatewayMemoryTx) error {
		var err error
		record, found, err = tx.Memory(t.Context(), project, id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return record, found
}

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

func TestMemoryOKFValidate(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	document := "---\ntype: Decision\ntimestamp: 2020-01-01\n---\n# Citations\n"
	file := filepath.Join(t.TempDir(), "input.md")
	if err := os.WriteFile(file, []byte(document), 0600); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{file, "-"} {
		t.Run(target, func(t *testing.T) {
			cmd := newCommand()
			var out bytes.Buffer
			cmd.Writer = &out
			cmd.ErrWriter = &bytes.Buffer{}
			cmd.Reader = strings.NewReader(document)
			if err := cmd.Run(context.Background(), []string{"amux", "memory", "okf", "validate", target}); err != nil {
				t.Fatal(err)
			}
			if got, want := out.String(), "<result status=\"okf_valid\" diagnostics=\"2\"/>\n"; got != want {
				t.Fatalf("got %q, want %q", got, want)
			}
		})
	}
	for _, args := range [][]string{{"amux", "memory", "okf", "validate"}, {"amux", "memory", "okf", "validate", file, "extra"}, {"amux", "memory", "okf", "validate", "-"}} {
		cmd := newCommand()
		cmd.ExitErrHandler = func(context.Context, *cli.Command, error) {}
		cmd.Writer = &bytes.Buffer{}
		cmd.ErrWriter = &bytes.Buffer{}
		cmd.Reader = strings.NewReader("---\ntype: ''\n---\nbody\n")
		if err := cmd.Run(context.Background(), args); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
}

func TestMemoryOKFValidatePinnedOutput(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_MEMORY")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_MEMORY not set")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	doc := "---\ntype: Decision\ntimestamp: 2020-01-01\n---\n# Citations\n"
	env := os.Environ()
	env = append(env, "AGENT_MEMORY_NO_UPDATE=1")
	for _, key := range []string{"HOME", "USERPROFILE", "XDG_CACHE_HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "AGENT_MEMORY_DIR", "AGENT_TOOLS_STATE_DIR"} {
		env = append(env, key+"="+home)
	}
	reference := exec.Command(binary, "okf", "validate", "-")
	reference.Dir = home
	reference.Env = env
	reference.Stdin = strings.NewReader(doc)
	want, err := reference.Output()
	if err != nil {
		t.Fatal(err)
	}
	command := newCommand()
	var out bytes.Buffer
	command.Writer = &out
	command.ErrWriter = &bytes.Buffer{}
	command.Reader = strings.NewReader(doc)
	if err := command.Run(context.Background(), []string{"amux", "memory", "okf", "validate", "-"}); err != nil {
		t.Fatal(err)
	}
	if out.String() != string(want) {
		t.Fatalf("native %q reference %q", out.String(), want)
	}
	invalid := "---\ntype: ''\n---\nbody\n"
	reference = exec.Command(binary, "okf", "validate", "-")
	reference.Dir, reference.Env, reference.Stdin = home, env, strings.NewReader(invalid)
	want, err = reference.CombinedOutput()
	if err == nil {
		t.Fatal("reference accepted invalid type")
	}
	command = newCommand()
	command.ExitErrHandler = func(context.Context, *cli.Command, error) {}
	var stderr bytes.Buffer
	command.Writer, command.ErrWriter, command.Reader = &bytes.Buffer{}, &stderr, strings.NewReader(invalid)
	if err := command.Run(context.Background(), []string{"amux", "memory", "okf", "validate", "-"}); err == nil {
		t.Fatal("accepted invalid type")
	}
	if stderr.String() != string(want) {
		t.Fatalf("native error %q reference %q", stderr.String(), want)
	}
}

func TestMemoryOKFValidatePinnedNegativeCases(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_MEMORY")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_MEMORY not set")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	invalid := filepath.Join(home, "invalid.md")
	if err := os.WriteFile(invalid, []byte{0xff}, 0600); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(home, "missing.md")
	cases := []struct {
		name  string
		args  []string
		stdin string
	}{
		{"invalid file", []string{invalid}, ""},
		{"invalid stdin", []string{"-"}, string([]byte{0xff})},
		{"missing", []string{missing}, ""},
		{"directory", []string{home}, ""},
		{"missing argument", nil, ""},
		{"extra argument", []string{invalid, "extra"}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := os.Environ()
			env = append(env, "AGENT_MEMORY_NO_UPDATE=1")
			for _, key := range []string{"HOME", "USERPROFILE", "XDG_CACHE_HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "AGENT_MEMORY_DIR", "AGENT_TOOLS_STATE_DIR"} {
				env = append(env, key+"="+home)
			}
			refArgs := append([]string{"okf", "validate"}, tc.args...)
			ref := exec.Command(binary, refArgs...)
			ref.Dir, ref.Env, ref.Stdin = home, env, strings.NewReader(tc.stdin)
			want, refErr := ref.CombinedOutput()
			if refErr == nil {
				t.Fatal("reference unexpectedly succeeded")
			}
			var refExit *exec.ExitError
			if !errors.As(refErr, &refExit) {
				t.Fatal(refErr)
			}
			command := newCommand()
			command.ExitErrHandler = func(context.Context, *cli.Command, error) {}
			var out, stderr bytes.Buffer
			command.Writer, command.ErrWriter, command.Reader = &out, &stderr, strings.NewReader(tc.stdin)
			args := append([]string{"amux", "memory", "okf", "validate"}, tc.args...)
			err := command.Run(context.Background(), args)
			var nativeExit cli.ExitCoder
			if !errors.As(err, &nativeExit) {
				t.Fatalf("native error %v", err)
			}
			if nativeExit.ExitCode() != refExit.ExitCode() {
				t.Fatalf("native status %d, reference %d", nativeExit.ExitCode(), refExit.ExitCode())
			}
			expected := string(want)
			for _, executable := range []string{"memory", "memory.exe"} {
				expected = strings.ReplaceAll(expected, "Usage: "+executable+" okf validate <FILE>", "Usage: amux memory okf validate <FILE>")
			}
			if stderr.String() != expected || out.Len() != 0 {
				t.Fatalf("native stdout=%q stderr=%q, reference=%q", out.String(), stderr.String(), expected)
			}
		})
	}
}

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

func TestMemoryPruneCLIRequiresExplicitApply(t *testing.T) {
	ctx := t.Context()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_PRUNE_KEY", "private-prune-key")
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "prune.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err = store.InsertProject(ctx, storage.Project{Ident: "alpha", ChannelName: "alpha", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	id := uuid.NewString()
	old := time.Now().Add(-100 * 24 * time.Hour).UnixMilli()
	if err = store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		if err := tx.InsertMemory(ctx, storage.GatewayMemory{ID: id, ProjectIdent: "alpha", ServerRevision: 1, MemoryType: "user", Content: "durable explanation", CreatedAt: old, UpdatedAt: old}); err != nil {
			return err
		}
		return tx.InitializeMemoryAccess(ctx, "alpha", id, true)
	}); err != nil {
		t.Fatal(err)
	}
	handler, err := gateway.NewHandler(store, "private-prune-key")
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
	if err = config.SaveClient(path, config.Client{GatewayEndpoint: server.URL, APIKeyEnv: "AMUX_PRUNE_KEY"}); err != nil {
		t.Fatal(err)
	}
	for _, apply := range []bool{false, true} {
		args := []string{"memory", "prune", "--project", "alpha"}
		if apply {
			args = append(args, "--apply")
		}
		output, err := runMemoryCLI(ctx, args...)
		var result memory.PruneResponse
		if err != nil || json.Unmarshal([]byte(output), &result) != nil || result.DryRun == apply || len(result.Items) != 1 || result.Items[0].ID != id {
			t.Fatalf("apply=%v result=%s error=%v", apply, output, err)
		}
		if err = store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
			_, found, err := tx.Memory(ctx, "alpha", id)
			if found == apply {
				t.Errorf("apply=%v record found=%v", apply, found)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = runMemoryCLI(ctx, "memory", "prune", "--project", "alpha", "--days", "0"); err == nil {
		t.Fatal("invalid age accepted")
	}
}

func TestMemoryRecallAndListPrivateGateway(t *testing.T) {
	ctx := t.Context()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_RECALL_KEY", "fixture-key")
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
	ids := make([]string, 12)
	if err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		for i := range ids {
			ids[i] = fmt.Sprintf("00000000-0000-4000-8000-%012d", i+1)
			r := storage.GatewayMemory{ID: ids[i], ProjectIdent: "alpha", ServerRevision: int64(i + 1), Content: "fixture", MemoryType: "user", Tags: []string{"one", "two"}, ContentHash: fmt.Sprint(i), UpdatedAt: int64(i)}
			if err := tx.InsertMemory(ctx, r); err != nil {
				return err
			}
		}
		return tx.InsertMemory(ctx, storage.GatewayMemory{ID: "ffffffff-0000-4000-8000-000000000001", ProjectIdent: "beta", ServerRevision: 1, Content: "foreign", MemoryType: "user", ContentHash: "foreign", UpdatedAt: 100})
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
	if err := config.SaveClient(filepath.Join(home, ".amux/config.yaml"), config.Client{GatewayEndpoint: server.URL, APIKeyEnv: "AMUX_RECALL_KEY"}); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) []storage.GatewayMemory {
		t.Helper()
		out, err := runMemoryCLI(ctx, args...)
		var records []storage.GatewayMemory
		if err != nil || json.Unmarshal([]byte(out), &records) != nil {
			t.Fatalf("%v: %s %v", args, out, err)
		}
		return records
	}
	if got := run("memory", "recall", "--project", "alpha", "--tags", "one, two", "--memory-type", "user"); len(got) != 10 || got[0].ID != ids[11] {
		t.Fatalf("recall=%+v", got)
	}
	if got := run("memory", "list", "--project", "alpha"); len(got) != 12 {
		t.Fatalf("list=%+v", got)
	}
	if got := run("memory", "list", "--project", "alpha", "--tags", "one,missing"); len(got) != 0 {
		t.Fatalf("filter=%+v", got)
	}
	if _, err := runMemoryCLI(ctx, "memory", "recall"); err == nil {
		t.Fatal("expected explicit scope")
	}
	if err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		for _, id := range ids {
			a, ok, err := tx.MemoryAccess(ctx, "alpha", id)
			if err != nil {
				return err
			}
			if ok && a.Count != 0 {
				return fmt.Errorf("access count for %s: %d", id, a.Count)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestMemoryRecordCommandsUseAuthenticatedGatewayAndEmitJSON(t *testing.T) {
	ctx := t.Context()
	clearWorkerBinding(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_MEMORY_CLI_TEST_KEY", "memory-cli-test-key")
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "memory-cli.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.InsertProject(ctx, storage.Project{Ident: "cli-project", ChannelName: "cli", RoomID: "cli", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	for _, ident := range []string{"live-project", "empty-project"} {
		if err := store.InsertProject(ctx, storage.Project{Ident: ident, ChannelName: ident, RoomID: ident, Kind: "adhoc"}); err != nil {
			t.Fatal(err)
		}
	}
	handler, err := gateway.NewHandler(store, "memory-cli-test-key")
	if err != nil {
		t.Fatal(err)
	}
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	host := httptest.NewServer(handler)
	defer host.Close()
	configPath, err := config.DefaultClientPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := config.SaveClient(configPath, config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_MEMORY_CLI_TEST_KEY"}); err != nil {
		t.Fatal(err)
	}
	output, err := runMemoryCLI(ctx, "memory", "projects")
	var projects memory.ProjectsResponse
	if err != nil || json.Unmarshal([]byte(output), &projects) != nil || len(projects.Projects) != 0 {
		t.Fatalf("empty projects output=%q result=%+v err=%v", output, projects, err)
	}
	if output, err := runMemoryCLI(ctx, "memory", "projects", "extra"); err == nil || output != "" {
		t.Fatalf("projects extra argument output=%q err=%v", output, err)
	}

	output, err = runMemoryCLI(ctx, "memory", "store", "--project", "cli-project", "--agent", "agent: Ω ", "--source-file", "../missing file.md", "Lesson from the gateway")
	if err != nil {
		t.Fatalf("store: %v, output=%s", err, output)
	}
	var stored memory.PushResult
	if err := json.Unmarshal([]byte(output), &stored); err != nil || stored.Action != "created" || stored.GatewayMemoryID == nil || stored.ServerRevision == nil {
		t.Fatalf("store JSON=%q parsed=%+v err=%v", output, stored, err)
	}
	id := *stored.GatewayMemoryID

	output, err = runMemoryCLI(ctx, "memory", "get", "--project", "cli-project", id)
	if err != nil {
		t.Fatalf("get: %v, output=%s", err, output)
	}
	var record storage.GatewayMemory
	if err := json.Unmarshal([]byte(output), &record); err != nil || record.ID != id || record.Content != "Lesson from the gateway" {
		t.Fatalf("get JSON=%q parsed=%+v err=%v", output, record, err)
	}
	var provenance struct {
		Current struct {
			Snapshot string `json:"snapshot_json"`
		} `json:"_amux_memory_current"`
	}
	raw, err := json.Marshal(record.Provenance)
	if err != nil || json.Unmarshal(raw, &provenance) != nil {
		t.Fatalf("provenance=%s err=%v", raw, err)
	}
	var snapshot struct {
		Agent      *string `json:"agent"`
		SourceFile *string `json:"source_file"`
	}
	if err := json.Unmarshal([]byte(provenance.Current.Snapshot), &snapshot); err != nil || snapshot.Agent == nil || *snapshot.Agent != "agent: Ω " || snapshot.SourceFile == nil || *snapshot.SourceFile != "../missing file.md" || record.SourceAgentID == nil || *record.SourceAgentID != "user" {
		t.Fatalf("snapshot=%+v record=%+v err=%v", snapshot, record, err)
	}

	output, err = runMemoryCLI(ctx, "memory", "update", "--project", "cli-project", id, "--content", "Updated gateway lesson")
	if err != nil {
		t.Fatalf("update: %v, output=%s", err, output)
	}
	var updated memory.PushResult
	if err := json.Unmarshal([]byte(output), &updated); err != nil || updated.Action != "updated" || updated.ServerRevision == nil || *updated.ServerRevision != 2 {
		t.Fatalf("update JSON=%q parsed=%+v err=%v", output, updated, err)
	}

	output, err = runMemoryCLI(ctx, "memory", "forget", "--project", "cli-project", id)
	if err != nil {
		t.Fatalf("forget: %v, output=%s", err, output)
	}
	var forgotten memory.PushResult
	if err := json.Unmarshal([]byte(output), &forgotten); err != nil || forgotten.Action != "tombstoned" {
		t.Fatalf("forget JSON=%q parsed=%+v err=%v", output, forgotten, err)
	}
	output, err = runMemoryCLI(ctx, "memory", "list", "--project", "cli-project")
	if err != nil {
		t.Fatalf("list: %v, output=%s", err, output)
	}
	var listed []storage.GatewayMemory
	if err := json.Unmarshal([]byte(output), &listed); err != nil || len(listed) != 0 {
		t.Fatalf("list JSON=%q parsed=%+v err=%v", output, listed, err)
	}
	for _, args := range [][]string{
		{"memory", "store", "--project", "live-project", "First live lesson"},
		{"memory", "store", "--project", "live-project", "Second live lesson"},
		{"memory", "store", "--scope", "global", "--memory-type", "preference", "Global preference"},
	} {
		if output, err := runMemoryCLI(ctx, args...); err != nil {
			t.Fatalf("seed %v: output=%q err=%v", args, output, err)
		}
	}
	output, err = runMemoryCLI(ctx, "memory", "projects")
	projects = memory.ProjectsResponse{}
	decodeErr := json.Unmarshal([]byte(output), &projects)
	want := []memory.Project{
		{ProjectIdent: memory.GlobalScopeIdent, MemoryCount: 1, ServerRevision: 1},
		{ProjectIdent: "cli-project", MemoryCount: 0, ServerRevision: 3},
		{ProjectIdent: "live-project", MemoryCount: 2, ServerRevision: 2},
	}
	if err != nil || decodeErr != nil || !reflect.DeepEqual(projects.Projects, want) {
		t.Fatalf("projects output=%q result=%+v err=%v decode=%v want=%+v", output, projects, err, decodeErr, want)
	}

	client, err := gatewayclient.New(host.URL, "memory-cli-test-key", host.Client())
	if err != nil {
		t.Fatal(err)
	}
	document := "---\r\nx-unknown: preserved\r\nx-agent-memory:\r\n  id: source-local-id\r\n  project: source-project\r\n  scope: project\r\n  edges:\r\n    - target: source-other-id\r\n      relation: cites\r\n---\r\nDocument body without final newline"
	conceptHash := strings.Repeat("a", 64)
	envelope, err := json.Marshal(map[string]any{"version": 1, "format": "okf-markdown", "revision": 5, "semantic_hash": conceptHash, "document": document})
	if err != nil {
		t.Fatal(err)
	}
	content, memoryType := "separate gateway content", "reference"
	response, err := client.PushMemories(ctx, "live-project", []memory.PushItem{{Content: &content, MemoryType: &memoryType, ConceptHash: &conceptHash, OKF: envelope}})
	if err != nil || response == nil || len(response.Results) != 1 || response.Results[0].GatewayMemoryID == nil {
		t.Fatalf("seed document response=%+v err=%v", response, err)
	}
	documentID := *response.Results[0].GatewayMemoryID
	output, err = runMemoryCLI(ctx, "memory", "okf", "get", "--project", "live-project", documentID)
	if err != nil || output != document {
		t.Fatalf("document output=%q err=%v want=%q", output, err, document)
	}
	current, err := memory.CurrentRecord(ctx, client, "live-project", documentID)
	if err != nil || current.Content != content || current.MemoryType != memoryType || current.ConceptHash == nil || *current.ConceptHash != conceptHash {
		t.Fatalf("snapshot read changed record: %+v err=%v", current, err)
	}
	if output, err = runMemoryCLI(ctx, "memory", "okf", "get", "--project", "cli-project", documentID); !errors.Is(err, memory.ErrRecordNotFound) || output != "" {
		t.Fatalf("wrong scope output=%q err=%v", output, err)
	}
	if _, err := memory.ForgetCurrent(ctx, client, "live-project", documentID); err != nil {
		t.Fatal(err)
	}
	if output, err = runMemoryCLI(ctx, "memory", "okf", "get", "--project", "live-project", documentID); !errors.Is(err, memory.ErrRecordNotFound) || output != "" {
		t.Fatalf("tombstone output=%q err=%v", output, err)
	}
	plainContent, plainType := "ordinary memory", "reference"
	plainResponse, err := client.PushMemories(ctx, "live-project", []memory.PushItem{{Content: &plainContent, MemoryType: &plainType}})
	if err != nil || plainResponse == nil || len(plainResponse.Results) != 1 || plainResponse.Results[0].GatewayMemoryID == nil {
		t.Fatalf("seed plain memory=%+v err=%v", plainResponse, err)
	}
	plain := plainResponse.Results[0]
	if output, err = runMemoryCLI(ctx, "memory", "okf", "get", "--project", "live-project", *plain.GatewayMemoryID); !errors.Is(err, memory.ErrRecordNoOKF) || output != "" {
		t.Fatalf("missing envelope output=%q err=%v", output, err)
	}
	globalType := "preference"
	global, err := client.PushMemories(ctx, memory.GlobalScopeIdent, []memory.PushItem{{Content: &content, MemoryType: &globalType, ConceptHash: &conceptHash, OKF: envelope}})
	if err != nil || global == nil || len(global.Results) != 1 || global.Results[0].GatewayMemoryID == nil {
		t.Fatalf("seed global document=%+v err=%v", global, err)
	}
	if output, err = runMemoryCLI(ctx, "memory", "okf", "get", "--scope", "global", *global.Results[0].GatewayMemoryID); err != nil || output != document {
		t.Fatalf("global document output=%q err=%v", output, err)
	}
	host.Close()
	for _, args := range [][]string{{"memory", "okf", "get"}, {"memory", "okf", "get", "first", "extra"}} {
		command := newCommand()
		command.ExitErrHandler = func(context.Context, *cli.Command, error) {}
		var out, stderr bytes.Buffer
		command.Writer, command.ErrWriter = &out, &stderr
		err := command.Run(ctx, append([]string{"amux"}, args...))
		var exit cli.ExitCoder
		if !errors.As(err, &exit) || exit.ExitCode() != 2 || out.Len() != 0 {
			t.Fatalf("invalid arguments %v output=%q err=%v", args, out.String(), err)
		}
	}
}

func TestMemoryRecordCommandsRequireExplicitGlobalTypeAndRejectMissingProject(t *testing.T) {
	ctx := t.Context()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_MEMORY_CLI_TEST_KEY", "memory-cli-test-key")
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "memory-cli.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	handler, err := gateway.NewHandler(store, "memory-cli-test-key")
	if err != nil {
		t.Fatal(err)
	}
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	host := httptest.NewServer(handler)
	defer host.Close()
	configPath, err := config.DefaultClientPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := config.SaveClient(configPath, config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_MEMORY_CLI_TEST_KEY"}); err != nil {
		t.Fatal(err)
	}

	output, err := runMemoryCLI(ctx, "memory", "store", "--scope", "global", "global lesson")
	if err != nil {
		t.Fatalf("global store without type output=%q err=%v", output, err)
	}
	var defaultStore memory.PushResult
	if err := json.Unmarshal([]byte(output), &defaultStore); err != nil || defaultStore.GatewayMemoryID == nil {
		t.Fatalf("default global store=%q %v", output, err)
	}
	output, err = runMemoryCLI(ctx, "memory", "get", "--scope", "global", *defaultStore.GatewayMemoryID)
	var defaultRecord storage.GatewayMemory
	if err != nil || json.Unmarshal([]byte(output), &defaultRecord) != nil || defaultRecord.MemoryType != "user" || defaultRecord.ProjectIdent != memory.GlobalScopeIdent {
		t.Fatalf("default global record=%q %v", output, err)
	}
	output, err = runMemoryCLI(ctx, "memory", "store", "--scope", "global", "--memory-type", "preference", "explicit global preference")
	if err != nil {
		t.Fatalf("global store: %v output=%s", err, output)
	}
	var stored memory.PushResult
	if err := json.Unmarshal([]byte(output), &stored); err != nil || stored.Action != "created" {
		t.Fatalf("global store JSON=%q result=%+v err=%v", output, stored, err)
	}
	output, err = runMemoryCLI(ctx, "memory", "list", "--project", "missing-project")
	var httpErr *gatewayclient.HTTPError
	if !errors.As(err, &httpErr) || httpErr.Status != 404 || output != "" {
		t.Fatalf("missing project output=%q err=%v", output, err)
	}
}

func TestMemoryUpdateCommandEmitsConflictJSONAndReturnsError(t *testing.T) {
	ctx := t.Context()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_MEMORY_CLI_TEST_KEY", "memory-cli-test-key")
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "memory-cli.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.InsertProject(ctx, storage.Project{Ident: "cli-project", ChannelName: "cli", RoomID: "cli", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	api, err := gateway.NewHandler(store, "memory-cli-test-key")
	if err != nil {
		t.Fatal(err)
	}
	var armed atomic.Bool
	recordID := ""
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/projects/cli-project/memories/push" && armed.Swap(false) {
			id := recordID
			content, base := "concurrent winner", int64(1)
			response, pushErr := memory.Push(ctx, store, "cli-project", memory.PushSource{}, []memory.PushItem{{GatewayMemoryID: &id, BaseRevision: &base, Content: &content}})
			if pushErr != nil || response == nil || len(response.Results) != 1 || response.Results[0].Action != "updated" {
				http.Error(w, fmt.Sprintf("failed to interleave competing update: %+v %v", response, pushErr), http.StatusInternalServerError)
				return
			}
		}
		api.ServeHTTP(w, r)
	})
	defer api.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	host := httptest.NewServer(handler)
	defer host.Close()
	configPath, err := config.DefaultClientPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := config.SaveClient(configPath, config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_MEMORY_CLI_TEST_KEY"}); err != nil {
		t.Fatal(err)
	}

	output, err := runMemoryCLI(ctx, "memory", "store", "--project", "cli-project", "Original")
	if err != nil {
		t.Fatalf("seed store: %v output=%s", err, output)
	}
	var stored memory.PushResult
	if err := json.Unmarshal([]byte(output), &stored); err != nil || stored.GatewayMemoryID == nil || stored.ServerRevision == nil {
		t.Fatalf("seed JSON=%q record=%+v err=%v", output, stored, err)
	}
	recordID = *stored.GatewayMemoryID
	armed.Store(true)
	output, err = runMemoryCLI(ctx, "memory", "update", "--project", "cli-project", recordID, "--content", "stale writer")
	if !errors.Is(err, memory.ErrRecordConflict) || output == "" {
		t.Fatalf("stale CLI update output=%q err=%v, want conflict and nonzero result", output, err)
	}
	var conflict memory.PushResult
	if decodeErr := json.Unmarshal([]byte(output), &conflict); decodeErr != nil || conflict.Action != "conflict" || conflict.Conflict == nil {
		t.Fatalf("conflict output=%q result=%+v err=%v", output, conflict, decodeErr)
	}
}

func runMemoryCLI(ctx context.Context, args ...string) (string, error) {
	var output, stderr bytes.Buffer
	command := newCommand()
	command.Writer, command.ErrWriter = &output, &stderr
	fullArgs := append([]string{"amux"}, args...)
	err := command.Run(ctx, fullArgs)
	return output.String(), err
}

// clearWorkerBinding makes a test run as a plain terminal even when the test
// process itself was started by a bound worker.
func clearWorkerBinding(t *testing.T) {
	t.Helper()
	for _, key := range []string{"AMUX_AGENT_SESSION_ID", "AMUX_AGENT_INSTANCE_ID", "AMUX_AGENT_PROVIDER", "AMUX_AGENT_OS", "AMUX_AGENT_CONVERSATION_ID"} {
		t.Setenv(key, "")
	}
}

func TestMemoryRetrievalCommandsUseExplicitGatewayScope(t *testing.T) {
	t.Setenv("AMUX_GATEWAY_PROJECT", "")
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_MEMORY_SEARCH_TEST_KEY", "search-secret")
	var mu sync.Mutex
	var requests []string
	var retrievals []memory.RetrievalRequest
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer search-secret" {
			t.Errorf("missing bearer authorization")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		mu.Lock()
		requests = append(requests, r.URL.Path)
		mu.Unlock()
		if r.Method != http.MethodPost {
			t.Errorf("method %s", r.Method)
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/projects/demo/memories/search":
			var request memory.RetrievalRequest
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Error(err)
			}
			if request.Query == "blue whale" && (request.Limit != 7 || request.ConceptType != "Concept" || request.Tag != "sea" || request.Rerank == nil || *request.Rerank || request.OnlyProject != "demo" || !request.NoProjectBoost || request.GraphDepth == nil || *request.GraphDepth != 2) {
				t.Errorf("request: %+v", request)
			} else if request.Query == "defaults" && (request.Limit != 10 || request.Rerank != nil || request.OnlyProject != "" || request.NoProjectBoost || (request.GraphDepth != nil && *request.GraphDepth != 0)) {
				t.Errorf("request: %+v", request)
			} else if (request.Query == "context-defaults" || request.Query == "context-zero") && request.Limit != 5 {
				t.Errorf("context default request: %+v", request)
			} else if request.Query == "context-override" && request.Limit != 8 {
				t.Errorf("request: %+v", request)
			}
			mu.Lock()
			retrievals = append(retrievals, request)
			mu.Unlock()
			_, _ = w.Write([]byte(`{"project_ident":"demo","model_identity":"fixture","results":[]}`))
		case "/v1/projects/__global__/memories/rebuild":
			_, _ = w.Write([]byte(`{"project_ident":"__global__","indexed":0,"skipped":0,"conflicts":0}`))
		default:
			t.Errorf("unexpected route %q", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer host.Close()
	path, err := config.DefaultClientPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := config.SaveClient(path, config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_MEMORY_SEARCH_TEST_KEY"}); err != nil {
		t.Fatal(err)
	}
	output, err := runMemoryCLI(t.Context(), "memory", "search", "--project", "demo", "--limit", "7", "--concept-type", "Concept", "--tag", "sea", "--rerank=false", "--only", "demo", "--no-project-boost", "--graph-depth", "2", "blue whale")
	if err != nil || !strings.Contains(output, `"project_ident":"demo"`) {
		t.Fatalf("search output=%q err=%v", output, err)
	}
	if output, err = runMemoryCLI(t.Context(), "memory", "search", "--project", "demo", "defaults"); err != nil || !strings.Contains(output, `"project_ident":"demo"`) {
		t.Fatalf("default search output=%q err=%v", output, err)
	}
	if output, err = runMemoryCLI(t.Context(), "memory", "context", "--project", "demo", "--graph-depth", "0", "context-defaults"); err != nil {
		t.Fatalf("context options output=%q err=%v", output, err)
	}
	if output, err = runMemoryCLI(t.Context(), "memory", "context", "--project", "demo", "--limit", "8", "context-override"); err != nil {
		t.Fatalf("context limit override output=%q err=%v", output, err)
	}
	if output, err = runMemoryCLI(t.Context(), "memory", "context", "--project", "demo", "--limit", "0", "context-zero"); err != nil {
		t.Fatalf("context zero limit output=%q err=%v", output, err)
	}
	output, err = runMemoryCLI(t.Context(), "memory", "rebuild-search", "--scope", "global")
	if err != nil || !strings.Contains(output, `"project_ident":"__global__"`) {
		t.Fatalf("rebuild output=%q err=%v", output, err)
	}
	for _, args := range [][]string{{"memory", "search", "--project", "demo", "--limit", "101", "query"}, {"memory", "search", "--project", "demo", "--graph-depth", "-1", "query"}, {"memory", "search", "--project", "demo"}, {"memory", "search", "query"}, {"memory", "rebuild-search", "--project", "demo", "extra"}} {
		if output, err := runMemoryCLI(t.Context(), args...); err == nil || output != "" {
			t.Fatalf("args %v output=%q err=%v", args, output, err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(requests) != 6 || len(retrievals) != 5 || retrievals[2].GraphDepth == nil || *retrievals[2].GraphDepth != 0 || retrievals[2].Limit != 5 || retrievals[3].Limit != 8 || retrievals[4].Limit != 5 {
		t.Fatalf("invalid invocations made requests: %v", requests)
	}
}

// TestMemoryUpdateCLIAndMCPStoreTheSameRecord applies each update to two
// identical records, one through `amux memory update` and one through the MCP
// memory_update tool, and requires the same stored result from both.
func TestMemoryUpdateCLIAndMCPStoreTheSameRecord(t *testing.T) {
	ctx := t.Context()
	// The launcher supplied guidance, so this update test needs no startup recall.
	t.Setenv("AMUX_DESKTOP_GUIDANCE", "")
	// Compare adapters running as the same caller, including writer attribution.
	for key, value := range map[string]string{
		"AMUX_AGENT_SESSION_ID":  "22222222-2222-4222-8222-222222222222",
		"AMUX_AGENT_INSTANCE_ID": "33333333-3333-4333-8333-333333333333",
		"AMUX_AGENT_PROVIDER":    "claude", "AMUX_AGENT_OS": "linux",
		"AMUX_AGENT_CONVERSATION_ID": "11111111-1111-4111-8111-111111111111",
	} {
		t.Setenv(key, value)
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_MEMORY_PARITY_TEST_KEY", "memory-parity-test-key")
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "parity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.InsertProject(ctx, storage.Project{Ident: "parity", ChannelName: "parity", RoomID: "parity", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	handler, err := gateway.NewHandler(store, "memory-parity-test-key")
	if err != nil {
		t.Fatal(err)
	}
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	host := httptest.NewServer(handler)
	defer host.Close()
	configPath, err := config.DefaultClientPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := config.SaveClient(configPath, config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_MEMORY_PARITY_TEST_KEY"}); err != nil {
		t.Fatal(err)
	}
	client, err := gatewayclient.New(host.URL, "memory-parity-test-key", host.Client())
	if err != nil {
		t.Fatal(err)
	}

	serverTransport, clientTransport := sdk.NewInMemoryTransports()
	mcpCtx, stopMCP := context.WithCancel(ctx)
	defer stopMCP()
	go func() {
		_ = newMCPCommand(serverTransport).Run(mcpCtx, []string{"amux", "--project", "parity",
			"--conversation", "11111111-1111-4111-8111-111111111111", "--session", "22222222-2222-4222-8222-222222222222",
			"--instance", "33333333-3333-4333-8333-333333333333", "--provider", "claude", "--os", "linux"})
	}()
	session, err := sdk.NewClient(&sdk.Implementation{Name: "parity-test", Version: "1"}, nil).Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	updateMCP := func(arguments map[string]string) (string, bool) {
		t.Helper()
		raw, err := json.Marshal(arguments)
		if err != nil {
			t.Fatal(err)
		}
		result, err := session.CallTool(ctx, &sdk.CallToolParams{Name: "memory_update", Arguments: json.RawMessage(raw)})
		if err != nil {
			return err.Error(), true
		}
		text := ""
		if len(result.Content) != 0 {
			text = result.Content[0].(*sdk.TextContent).Text
		}
		return text, result.IsError
	}

	// Each kind creates one more record. The gateway links a repeated plain
	// push to the earlier record, so every record gets its own content.
	created := 0
	nextContent := func() string {
		created++
		return fmt.Sprintf("original parity content %d", created)
	}
	startTags := []string{"one", "two"}
	pushed := func(scope, content string, item memory.PushItem) string {
		t.Helper()
		memoryType := "user"
		item.Content, item.MemoryType, item.Tags = &content, &memoryType, &startTags
		response, err := client.PushMemories(ctx, scope, []memory.PushItem{item})
		if err != nil || len(response.Results) != 1 || response.Results[0].Action != "created" {
			t.Fatalf("push fixture=%+v err=%v", response, err)
		}
		return *response.Results[0].GatewayMemoryID
	}
	kinds := map[string]func(scope, content string) string{
		"stored": func(scope, content string) string {
			result, err := memory.StoreCurrent(ctx, client, scope, memory.StoreRequest{Content: content, Tags: startTags})
			if err != nil {
				t.Fatal(err)
			}
			return *result.GatewayMemoryID
		},
		"plain": func(scope, content string) string { return pushed(scope, content, memory.PushItem{}) },
		"document without snapshot": func(scope, content string) string {
			hash := strings.Repeat("c", 64)
			okf, err := json.Marshal(map[string]any{"version": 1, "format": "okf-markdown", "revision": 2, "semantic_hash": hash,
				"document": "---\ntype: Runbook\ntitle: Kept title\ndescription: Kept description\n---\n" + content})
			if err != nil {
				t.Fatal(err)
			}
			return pushed(scope, content, memory.PushItem{ConceptHash: &hash, OKF: okf})
		},
	}
	type update struct {
		name                string
		content, typ, tags  *string
		wantContent, wantTy string
		wantTags            []string
	}
	text := func(value string) *string { return &value }
	updates := []update{
		{name: "content only", content: text("new content"), wantContent: "new content", wantTy: "user", wantTags: startTags},
		{name: "tags only", tags: text("three, four"), wantTy: "user", wantTags: []string{"three", "four"}},
		{name: "clear tags", tags: text(""), wantTy: "user", wantTags: []string{}},
		{name: "type only", typ: text("feedback"), wantTy: "feedback", wantTags: startTags},
		{name: "all three", content: text("all new"), typ: text("reference"), tags: text("five"), wantContent: "all new", wantTy: "reference", wantTags: []string{"five"}},
	}
	// Cover both scopes, all record layouts, and all update shapes in the
	// default matrix. The integration run exercises every combination.
	defaultChanges := map[string]string{
		"project/stored":                    "content only",
		"project/plain":                     "tags only",
		"project/document without snapshot": "clear tags",
		"global/stored":                     "type only",
		"global/plain":                      "all three",
		"global/document without snapshot":  "content only",
	}
	integration := os.Getenv("AMUX_INTEGRATION") == "1"
	for _, scope := range []string{"parity", memory.GlobalScopeIdent} {
		scopeArgs, scopeName := []string{"--project", "parity"}, "project"
		if scope == memory.GlobalScopeIdent {
			scopeArgs, scopeName = []string{"--scope", "global"}, "global"
		}
		for kind, create := range kinds {
			for _, change := range updates {
				if !integration && change.name != defaultChanges[scopeName+"/"+kind] {
					continue
				}
				t.Run(scopeName+"/"+kind+"/"+change.name, func(t *testing.T) {
					cliStart, mcpStart := nextContent(), nextContent()
					cliID, mcpID := create(scope, cliStart), create(scope, mcpStart)
					cliBefore, err := memory.CurrentRecord(ctx, client, scope, cliID)
					if err != nil {
						t.Fatal(err)
					}
					mcpBefore, err := memory.CurrentRecord(ctx, client, scope, mcpID)
					if err != nil {
						t.Fatal(err)
					}
					// The CLI call selects its record by ID prefix, the MCP call by full ID.
					cliArgs := append([]string{"memory", "update"}, scopeArgs...)
					mcpArgs := map[string]string{"id": mcpID, "scope": scopeName}
					if change.content != nil {
						cliArgs, mcpArgs["content"] = append(cliArgs, "--content", *change.content), *change.content
					}
					if change.typ != nil {
						cliArgs, mcpArgs["memory_type"] = append(cliArgs, "--memory-type", *change.typ), *change.typ
					}
					if change.tags != nil {
						cliArgs, mcpArgs["tags"] = append(cliArgs, "--tags", *change.tags), *change.tags
					}
					if output, err := runMemoryCLI(ctx, append(cliArgs, cliID[:8])...); err != nil || !strings.Contains(output, `"action":"updated"`) {
						t.Fatalf("CLI update output=%q err=%v", output, err)
					}
					if output, failed := updateMCP(mcpArgs); failed || !strings.Contains(output, `"action":"updated"`) {
						t.Fatalf("MCP update output=%q failed=%v", output, failed)
					}
					cliAfter, err := memory.CurrentRecord(ctx, client, scope, cliID)
					if err != nil {
						t.Fatal(err)
					}
					mcpAfter, err := memory.CurrentRecord(ctx, client, scope, mcpID)
					if err != nil {
						t.Fatal(err)
					}
					for adapter, pair := range map[string][2]storage.GatewayMemory{"CLI": {cliBefore, cliAfter}, "MCP": {mcpBefore, mcpAfter}} {
						before, after := pair[0], pair[1]
						wantContent := change.wantContent
						if wantContent == "" {
							wantContent = before.Content
						}
						if after.Content != wantContent || after.MemoryType != change.wantTy || !slices.Equal(after.Tags, change.wantTags) {
							t.Fatalf("%s stored content=%q type=%q tags=%v", adapter, after.Content, after.MemoryType, after.Tags)
						}
						if after.ID != before.ID || after.ProjectIdent != before.ProjectIdent || after.CreatedAt != before.CreatedAt {
							t.Fatalf("%s changed identity: before=%+v after=%+v", adapter, before, after)
						}
						// Two records share one scope revision counter, so each update
						// advances its own record past both earlier writes exactly once.
						if after.ServerRevision <= before.ServerRevision {
							t.Fatalf("%s revision %d did not advance from %d", adapter, after.ServerRevision, before.ServerRevision)
						}
					}
					if mcpAfter.ServerRevision != cliAfter.ServerRevision+1 {
						t.Fatalf("each update must write once: CLI revision=%d MCP revision=%d", cliAfter.ServerRevision, mcpAfter.ServerRevision)
					}
					if got, want := comparableMemory(t, mcpAfter, mcpStart), comparableMemory(t, cliAfter, cliStart); got != want {
						t.Fatalf("stored records differ\nCLI: %s\nMCP: %s", want, got)
					}
					if kind != "plain" && !strings.HasSuffix(storedDocument(t, cliAfter), cliAfter.Content) {
						t.Fatalf("stored document does not carry the content: %q", storedDocument(t, cliAfter))
					}
					if kind == "document without snapshot" && !strings.Contains(storedDocument(t, cliAfter), "title: Kept title\ndescription: Kept description") {
						t.Fatalf("stored document lost its description: %q", storedDocument(t, cliAfter))
					}
				})
			}
		}
	}

	t.Run("no fields", func(t *testing.T) {
		id := kinds["stored"]("parity", nextContent())
		_, cliErr := runMemoryCLI(ctx, "memory", "update", "--project", "parity", id)
		mcpOutput, failed := updateMCP(map[string]string{"id": id})
		const want = "at least one of content, memory type or tags"
		if cliErr == nil || !strings.Contains(cliErr.Error(), want) || !failed || !strings.Contains(mcpOutput, want) {
			t.Fatalf("CLI err=%v MCP output=%q failed=%v", cliErr, mcpOutput, failed)
		}
	})
}

func storedDocument(t *testing.T, record storage.GatewayMemory) string {
	t.Helper()
	var envelope struct {
		Document string `json:"document"`
	}
	if err := json.Unmarshal(record.OKF, &envelope); err != nil {
		t.Fatalf("stored OKF envelope: %v", err)
	}
	return envelope.Document
}

// comparableMemory renders everything an update stores except the values that
// must differ between two records: the ID, the starting content, revisions,
// timestamps and the hashes that cover them.
func comparableMemory(t *testing.T, record storage.GatewayMemory, startContent string) string {
	t.Helper()
	view := map[string]any{"content": record.Content, "type": record.MemoryType, "tags": record.Tags,
		"has_concept_hash": record.ConceptHash != nil, "source_agent": record.SourceAgentID, "source_client": record.SourceClient}
	if len(record.OKF) != 0 {
		view["document"] = storedDocument(t, record)
	}
	var root map[string]json.RawMessage
	provenance, err := json.Marshal(record.Provenance)
	if err != nil {
		t.Fatal(err)
	}
	if json.Unmarshal(provenance, &root) == nil && root["_amux_memory_current"] != nil {
		var current struct {
			SnapshotJSON     string `json:"snapshot_json"`
			SemanticRevision int64  `json:"semantic_revision"`
		}
		if err := json.Unmarshal(root["_amux_memory_current"], &current); err != nil {
			t.Fatal(err)
		}
		view["snapshot"], view["semantic_revision"] = current.SnapshotJSON, current.SemanticRevision
	}
	encoded, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(strings.ReplaceAll(string(encoded), record.ID, "ID"), startContent, "START")
}
