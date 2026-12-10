package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/storage"
)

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
