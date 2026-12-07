package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/storage"
)

func TestUnboundGlobalMemoryDoesNotRequireGit(t *testing.T) {
	ctx := t.Context()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_BUNDLED_DIR", t.TempDir())
	t.Setenv("AMUX_UNBOUND_GLOBAL_KEY", "fixture-key")
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err = store.InsertProject(ctx, storage.Project{Ident: "foreign", ChannelName: "foreign", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	handler, err := gateway.NewHandler(store, "fixture-key")
	if err != nil {
		t.Fatal(err)
	}
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	var searches atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/projects/__global__/memories/search" {
			searches.Add(1)
			http.Error(w, "fixture model unavailable", http.StatusServiceUnavailable)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	defer server.Close()
	path, err := config.DefaultClientPath()
	if err != nil {
		t.Fatal(err)
	}
	if err = config.SaveClient(path, config.Client{GatewayEndpoint: server.URL, APIKeyEnv: "AMUX_UNBOUND_GLOBAL_KEY"}); err != nil {
		t.Fatal(err)
	}
	for _, gitRepo := range []bool{false, true} {
		name := "no_git"
		if gitRepo {
			name = "invalid_origin"
		}
		t.Run(name, func(t *testing.T) {
			directory := t.TempDir()
			if gitRepo {
				if _, err := exec.LookPath("git"); err != nil {
					t.Skip("git unavailable")
				}
				for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", "/nonexistent/private-remote"}} {
					cmd := exec.Command("git", args...)
					cmd.Dir = directory
					cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
					if output, e := cmd.CombinedOutput(); e != nil {
						t.Fatalf("git: %s %v", output, e)
					}
				}
			}
			if err := os.MkdirAll(filepath.Join(directory, "knowledge", "import"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(directory, "knowledge", "import", "manifest.json"), []byte(`{"destination_project":"foreign","source_project":"__global__"}`), 0600); err != nil {
				t.Fatal(err)
			}
			session, sessionCtx := startUnboundFixture(t, directory)
			call := func(name string, args map[string]any, fail bool) string {
				t.Helper()
				r := unboundCall(t, sessionCtx, session, name, args)
				if r.IsError != fail {
					t.Fatalf("%s: %s error=%v", name, codeSymbolText(t, r), r.IsError)
				}
				return codeSymbolText(t, r)
			}
			output := call("memory_store", map[string]any{"scope": "global", "content": "private global " + name}, false)
			var receipt memory.PushResult
			if json.Unmarshal([]byte(output), &receipt) != nil || receipt.GatewayMemoryID == nil || receipt.ServerRevision == nil {
				t.Fatalf("store %s", output)
			}
			id := *receipt.GatewayMemoryID
			if got := call("memory_get", map[string]any{"scope": "global", "ids": id}, false); !strings.Contains(got, id) {
				t.Fatalf("global get %s", got)
			}
			var updated memory.PushResult
			if got := call("memory_update", map[string]any{"scope": "global", "id": id, "content": "updated global " + name}, false); json.Unmarshal([]byte(got), &updated) != nil || updated.Action != "updated" || updated.ServerRevision == nil {
				t.Fatalf("global update %s", got)
			}
			if got := call("memory_recall", map[string]any{"scope": "global"}, false); !strings.Contains(got, id) {
				t.Fatalf("global recall %s", got)
			}
			if got := call("memory_projects", map[string]any{}, false); !strings.Contains(got, "__global__") || strings.Contains(got, "*__global__") {
				t.Fatalf("projects %s", got)
			}
			call("memory_okf_get", map[string]any{"scope": "global", "target": id}, false)
			call("memory_okf_list", map[string]any{"bundle": "okf+memory://global/"}, false)
			call("memory_okf_put", map[string]any{"bundle": "okf+memory://global/", "content": "---\ntype: Agent Memory/user\n---\npreview"}, false)
			call("memory_prune", map[string]any{"scope": "global"}, false)
			call("memory_copy", map[string]any{"scope": "global", "id": id, "to": memory.GlobalScopeIdent, "base_revision": *updated.ServerRevision}, false)
			before := searches.Load()
			call("memory_search", map[string]any{"scope": "global", "query": "fixture"}, true)
			if searches.Load() != before+1 {
				t.Fatal("global search did not reach global gateway route")
			}
			call("memory_recall", map[string]any{}, true)
			call("memory_store", map[string]any{"content": "project without origin"}, true)
			call("memory_copy", map[string]any{"scope": "global", "to": "foreign", "base_revision": 1}, true)
			call("memory_okf_list", map[string]any{"bundle": "okf+memory://project/foreign/"}, true)
			call("memory_recall", map[string]any{"scope": "global", "project": "foreign"}, true)
		})
	}
	t.Setenv("AMUX_UNBOUND_GLOBAL_KEY", "wrong-key")
	unauthorizedDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(unauthorizedDir, "knowledge", "import"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(unauthorizedDir, "knowledge", "import", "manifest.json"), []byte(`{"destination_project":"foreign","source_project":"__global__"}`), 0600); err != nil {
		t.Fatal(err)
	}
	session, sessionCtx := startUnboundFixture(t, unauthorizedDir)
	for _, tc := range []struct {
		name string
		args map[string]any
	}{{"memory_projects", map[string]any{}}, {"memory_recall", map[string]any{"scope": "global"}}, {"memory_store", map[string]any{"scope": "global", "content": "not authorized"}}} {
		r := unboundCall(t, sessionCtx, session, tc.name, tc.args)
		if !r.IsError || !strings.Contains(codeSymbolText(t, r), "401") {
			t.Fatalf("%s authorization: %+v", tc.name, r)
		}
	}
}
