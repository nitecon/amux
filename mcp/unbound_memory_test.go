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

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/testfixture"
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

func startUnboundFixture(t *testing.T, directory string) (*sdk.ClientSession, context.Context) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	sv, cl := sdk.NewInMemoryTransports()
	done := make(chan error, 1)
	go func() { done <- Start(ctx, sv, Binding{Directory: &directory}) }()
	client := sdk.NewClient(&sdk.Implementation{Name: "unbound-fixture", Version: "1"}, nil)
	session, err := client.Connect(ctx, cl, nil)
	if err != nil {
		cancel()
		t.Fatalf("unbound initialize: %v", err)
	}
	t.Cleanup(func() {
		session.Close()
		cancel()
		if err := <-done; err != nil {
			t.Errorf("unbound shutdown: %v", err)
		}
	})
	return session, ctx
}
func unboundCall(t *testing.T, ctx context.Context, session *sdk.ClientSession, name string, args map[string]any) *sdk.CallToolResult {
	t.Helper()
	result, err := session.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return result
}
func TestUnboundNativeCheckoutWithoutConfigurationOrHelpers(t *testing.T) {
	home, helpers := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_BUNDLED_DIR", helpers)
	marker := filepath.Join(t.TempDir(), "helper-marker")
	t.Setenv("AMUX_BUNDLED_RUNNER_FIXTURE", "1")
	t.Setenv("AMUX_BUNDLED_RUNNER_FIXTURE_MARKER", marker)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"agent-tools", "memory"} {
		testfixture.CopyExecutable(t, exe, filepath.Join(helpers, bundledToolFileName(name)))
	}
	main, other := symbolMCPWorktrees(t)
	for _, fixture := range []struct{ root, title string }{{main, "Primary guide"}, {other, "Other guide"}} {
		root := filepath.Join(fixture.root, ".agents/knowledge")
		if err := os.MkdirAll(root, 0700); err != nil {
			t.Fatal(err)
		}
		body := "---\ntype: Guide\ntitle: " + fixture.title + "\n---\n# " + fixture.title + "\n\n## Steps\nprivate marker\n"
		if err := os.WriteFile(filepath.Join(root, "guide.md"), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	a, ctx := startUnboundFixture(t, main)
	b, otherCtx := startUnboundFixture(t, other)
	checks := []struct {
		name string
		args map[string]any
		want string
	}{
		{"code_symbol", map[string]any{"name": "Shared"}, "func Shared"},
		{"code_search", map[string]any{"query": "Shared"}, "Shared"},
		{"code_search", map[string]any{"query": "private", "type": "knowledge"}, ".agents/knowledge/guide.md"},
		{"knowledge_get", map[string]any{"resource": "Primary guide"}, "Primary guide"},
		{"doc_section", map[string]any{"file": "Primary guide", "section": "Steps"}, "private marker"},
		{"knowledge_graph", map[string]any{"resource": "Primary guide"}, "No matching relationships"},
		{"knowledge_refs", map[string]any{"resource": "Primary guide"}, "No matching relationships"},
		{"build_index", map[string]any{}, "local checkout"},
		{"search_symbols", map[string]any{"query": "Shared"}, "Shared"},
	}
	for _, tc := range checks {
		got := unboundCall(t, ctx, a, tc.name, tc.args)
		if got.IsError || !strings.Contains(codeSymbolText(t, got), tc.want) {
			t.Fatalf("%s=%q error=%v", tc.name, codeSymbolText(t, got), got.IsError)
		}
	}
	isolated := unboundCall(t, otherCtx, b, "knowledge_get", map[string]any{"resource": "Primary guide"})
	if !isolated.IsError {
		t.Fatalf("foreign worktree leaked: %s", codeSymbolText(t, isolated))
	}
	if err := os.WriteFile(filepath.Join(main, "Primary guide"), []byte("physical takes priority\n"), 0600); err != nil {
		t.Fatal(err)
	}
	physical := unboundCall(t, ctx, a, "code_read", map[string]any{"file": "Primary guide"})
	if physical.IsError || codeSymbolText(t, physical) != "physical takes priority\n" {
		t.Fatalf("physical priority=%q err=%v", codeSymbolText(t, physical), physical.IsError)
	}
	if err := os.WriteFile(filepath.Join(main, "main.go"), []byte("package demo\nfunc UpdatedUnbound() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	updated := unboundCall(t, ctx, a, "code_search", map[string]any{"query": "UpdatedUnbound"})
	if updated.IsError || !strings.Contains(codeSymbolText(t, updated), "UpdatedUnbound") {
		t.Fatalf("edited search=%q err=%v", codeSymbolText(t, updated), updated.IsError)
	}
	otherSearch := unboundCall(t, otherCtx, b, "code_search", map[string]any{"query": "UpdatedUnbound"})
	if otherSearch.IsError || strings.Contains(codeSymbolText(t, otherSearch), "UpdatedUnbound") {
		t.Fatalf("foreign edit=%q err=%v", codeSymbolText(t, otherSearch), otherSearch.IsError)
	}
	missing := unboundCall(t, ctx, a, "memory_search", map[string]any{"query": "fixture"})
	if !missing.IsError {
		t.Fatal("memory call accepted missing gateway config")
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("helper executed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".amux")); !os.IsNotExist(err) {
		t.Fatalf("offline calls created config: %v", err)
	}
}
func TestUnboundMemoryBindsUniqueCanonicalOrigin(t *testing.T) {
	ctx := t.Context()
	home, root := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_UNBOUND_KEY", "secret")
	git := func(args ...string) {
		t.Helper()
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s %v", args, out, err)
		}
	}
	git("init", "-q")
	git("remote", "add", "origin", "https://github.com/example/unique.git")
	if err := os.MkdirAll(filepath.Join(root, "knowledge/import"), 0700); err != nil {
		t.Fatal(err)
	}
	manifest := `{"source_namespace":"fixture","source_project":"source","destination_project":"unrelated","source_sha256":"` + strings.Repeat("a", 64) + `","excluded":{},"step":1,"total":1,"complete":true}`
	if err := os.WriteFile(filepath.Join(root, "knowledge/import/manifest.json"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", "knowledge/import/manifest.json")
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	remote := "github.com/example/unique"
	if err := store.InsertProject(ctx, storage.Project{Ident: "unique", ChannelName: "unique", Kind: "repo", CanonicalRemote: &remote}); err != nil {
		t.Fatal(err)
	}
	handler, err := gateway.NewHandler(store, "secret")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	if err := config.SaveClient(filepath.Join(home, ".amux/config.yaml"), config.Client{GatewayEndpoint: server.URL, APIKeyEnv: "AMUX_UNBOUND_KEY"}); err != nil {
		t.Fatal(err)
	}
	session, callCtx := startUnboundFixture(t, root)
	local := unboundCall(t, callCtx, session, "code_search", map[string]any{"query": "fixture", "type": "knowledge"})
	if local.IsError {
		t.Fatalf("local manifest=%s", codeSymbolText(t, local))
	}
	result := unboundCall(t, callCtx, session, "memory_store", map[string]any{"content": "unbound durable fixture"})
	if result.IsError {
		t.Fatalf("store=%s", codeSymbolText(t, result))
	}
	var receipt struct {
		GatewayMemoryID *string `json:"gateway_memory_id"`
	}
	if err := json.Unmarshal([]byte(codeSymbolText(t, result)), &receipt); err != nil || receipt.GatewayMemoryID == nil {
		t.Fatalf("receipt=%+v err=%v", receipt, err)
	}
	got := unboundCall(t, callCtx, session, "memory_get", map[string]any{"ids": *receipt.GatewayMemoryID})
	if got.IsError || !strings.Contains(codeSymbolText(t, got), "unbound durable fixture") || !strings.Contains(codeSymbolText(t, got), `"project_ident":"unique"`) {
		t.Fatalf("get=%s err=%v", codeSymbolText(t, got), got.IsError)
	}
	if err := store.InsertProject(ctx, storage.Project{Ident: "ambiguous", ChannelName: "ambiguous", Kind: "repo", CanonicalRemote: &remote}); err != nil {
		t.Fatal(err)
	}
	ambiguous := unboundCall(t, callCtx, session, "memory_store", map[string]any{"content": "must not write"})
	if !ambiguous.IsError || !strings.Contains(codeSymbolText(t, ambiguous), "multiple gateway projects") {
		t.Fatalf("ambiguity=%s err=%v", codeSymbolText(t, ambiguous), ambiguous.IsError)
	}
	git("remote", "set-url", "origin", "https://github.com/example/not-matched.git")
	absent := unboundCall(t, callCtx, session, "memory_store", map[string]any{"content": "must not write"})
	if !absent.IsError || !strings.Contains(codeSymbolText(t, absent), "no gateway project") {
		t.Fatalf("missing=%s err=%v", codeSymbolText(t, absent), absent.IsError)
	}
}

func TestUnboundInitializationIgnoresUnavailableGateway(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_UNBOUND_KEY", "fixture")
	git := exec.CommandContext(t.Context(), "git", "init", "-q", root)
	if out, err := git.CombinedOutput(); err != nil {
		t.Fatalf("git init: %s %v", out, err)
	}
	git = exec.CommandContext(t.Context(), "git", "-C", root, "remote", "add", "origin", "https://github.com/example/missing")
	if out, err := git.CombinedOutput(); err != nil {
		t.Fatalf("git remote: %s %v", out, err)
	}
	if err := os.WriteFile(filepath.Join(root, "local.go"), []byte("package fixture\nfunc LocalOnly() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".amux"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".amux/config.yaml"), []byte("invalid: ["), 0600); err != nil {
		t.Fatal(err)
	}
	session, ctx := startUnboundFixture(t, root)
	result := unboundCall(t, ctx, session, "code_search", map[string]any{"query": "LocalOnly"})
	if result.IsError || !strings.Contains(codeSymbolText(t, result), "LocalOnly") {
		t.Fatalf("offline=%s err=%v", codeSymbolText(t, result), result.IsError)
	}
	memoryResult := unboundCall(t, ctx, session, "memory_search", map[string]any{"query": "fixture"})
	if !memoryResult.IsError {
		t.Fatal("invalid gateway config accepted")
	}
	if err := config.SaveClient(filepath.Join(home, ".amux/config.yaml"), config.Client{GatewayEndpoint: "http://127.0.0.1:1", APIKeyEnv: "AMUX_UNBOUND_KEY"}); err != nil {
		t.Fatal(err)
	}
	unavailable := unboundCall(t, ctx, session, "memory_search", map[string]any{"query": "fixture"})
	if !unavailable.IsError {
		t.Fatal("unavailable gateway accepted")
	}
	result = unboundCall(t, ctx, session, "code_search", map[string]any{"query": "LocalOnly"})
	if result.IsError || !strings.Contains(codeSymbolText(t, result), "LocalOnly") {
		t.Fatalf("offline after gateway failure=%s err=%v", codeSymbolText(t, result), result.IsError)
	}
}

func TestUnboundNativeWorksOutsideGit(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_BUNDLED_DIR", t.TempDir())
	if err := os.WriteFile(filepath.Join(root, "standalone.go"), []byte("package local\nfunc StandaloneOnly() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".agents/knowledge"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".agents/knowledge/local.md"), []byte("---\ntype: Guide\ntitle: Local manual\n---\n# Local manual\n"), 0600); err != nil {
		t.Fatal(err)
	}
	session, ctx := startUnboundFixture(t, root)
	for _, tc := range []struct {
		name string
		args map[string]any
		want string
	}{{"code_search", map[string]any{"query": "StandaloneOnly"}, "StandaloneOnly"}, {"knowledge_get", map[string]any{"resource": "Local manual"}, "Local manual"}} {
		result := unboundCall(t, ctx, session, tc.name, tc.args)
		if result.IsError || !strings.Contains(codeSymbolText(t, result), tc.want) {
			t.Fatalf("%s=%q err=%v", tc.name, codeSymbolText(t, result), result.IsError)
		}
	}
}
