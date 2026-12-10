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
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nitecon/amux/bundledtools"
	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/testfixture"
)

func TestNativeCodeSearchUsesSelectedWorktreesWithoutHelpers(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git unavailable")
	}
	ctx := t.Context()
	main, task := symbolMCPWorktrees(t)
	if err := os.WriteFile(filepath.Join(main, "main.go"), []byte("package demo\nfunc MainOnly() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(task, "main.go"), []byte("package demo\nfunc TaskOnly() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(task, "task-note.txt"), []byte("task dirty file\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, fixture := range []struct{ dir, title string }{{main, "MainGuidance"}, {task, "TaskGuidance"}} {
		name := filepath.Join(fixture.dir, ".agents", "knowledge")
		if err := os.MkdirAll(name, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(name, "guide.md"), []byte("---\ntype: Guide\ntitle: "+fixture.title+"\n---\n# "+fixture.title+"\nneedle shared\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "gateway.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	remote := "github.com/example/demo"
	if err = store.InsertProject(ctx, storage.Project{Ident: "demo", ChannelName: "demo", Kind: "repo", CanonicalRemote: &remote}); err != nil {
		t.Fatal(err)
	}
	handler, err := gateway.NewHandler(store, "code-symbol-test-secret")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	home, bundles := t.TempDir(), t.TempDir()
	if err = config.SaveClient(filepath.Join(home, ".amux", "config.yaml"), config.Client{GatewayEndpoint: server.URL, APIKeyEnv: "AMUX_CODE_SYMBOL_TEST_KEY"}); err != nil {
		t.Fatal(err)
	}
	a, ca := connectCodeSymbolMCP(t, home, bundles, main, true)
	defer a.Close()
	b, cb := connectCodeSymbolMCP(t, home, bundles, task, true)
	defer b.Close()
	list, err := a.ListTools(ca, nil)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, tool := range list.Tools {
		if tool.Name == "code_search" {
			found = true
		}
	}
	if !found {
		t.Fatal("native code_search missing without helper")
	}
	call := func(ctx context.Context, s *sdk.ClientSession, args map[string]string) *sdk.CallToolResult {
		t.Helper()
		raw, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		r, err := s.CallTool(ctx, &sdk.CallToolParams{Name: "code_search", Arguments: json.RawMessage(raw)})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	x := call(ca, a, map[string]string{"query": "Only"})
	y := call(cb, b, map[string]string{"query": "Only", "type": "symbol"})
	if x.IsError || !strings.Contains(codeSymbolText(t, x), "MainOnly") || strings.Contains(codeSymbolText(t, x), "TaskOnly") {
		t.Fatalf("main search error=%v text=%q", x.IsError, codeSymbolText(t, x))
	}
	if y.IsError || !strings.Contains(codeSymbolText(t, y), "TaskOnly") || strings.Contains(codeSymbolText(t, y), "MainOnly") {
		t.Fatalf("task search error=%v text=%q", y.IsError, codeSymbolText(t, y))
	}
	knowledge := call(ca, a, map[string]string{"query": "needle AND shared", "type": "knowledge"})
	if knowledge.IsError || !strings.Contains(codeSymbolText(t, knowledge), "guide.md") {
		t.Fatalf("main knowledge=%q error=%v", codeSymbolText(t, knowledge), knowledge.IsError)
	}
	other := call(cb, b, map[string]string{"query": "TaskGuidance OR absent", "type": "knowledge"})
	if other.IsError || !strings.Contains(codeSymbolText(t, other), "guide.md") || strings.Contains(codeSymbolText(t, other), "MainGuidance") {
		t.Fatalf("task knowledge=%q error=%v", codeSymbolText(t, other), other.IsError)
	}
	foreign := call(ca, a, map[string]string{"query": "TaskGuidance", "type": "knowledge"})
	if foreign.IsError || codeSymbolText(t, foreign) != "" {
		t.Fatalf("foreign knowledge=%q error=%v", codeSymbolText(t, foreign), foreign.IsError)
	}
	combined := call(ca, a, map[string]string{"query": "MainOnly", "type": "all"})
	if combined.IsError || !strings.Contains(codeSymbolText(t, combined), "symbol") || !strings.Contains(codeSymbolText(t, combined), "MainOnly") {
		t.Fatalf("all=%q error=%v", codeSymbolText(t, combined), combined.IsError)
	}
	if invalid := call(ca, a, map[string]string{"query": `"unfinished`, "type": "knowledge"}); !invalid.IsError {
		t.Fatalf("invalid FTS accepted: %q", codeSymbolText(t, invalid))
	}
	if limited := call(ca, a, map[string]string{"query": "needle", "type": "knowledge", "limit": "0"}); limited.IsError || codeSymbolText(t, limited) != "" {
		t.Fatalf("zero FTS=%q error=%v", codeSymbolText(t, limited), limited.IsError)
	}
	f := call(cb, b, map[string]string{"query": "task-note", "type": "file"})
	if f.IsError || !strings.Contains(codeSymbolText(t, f), "task-note.txt") {
		t.Fatalf("file search error=%v text=%q", f.IsError, codeSymbolText(t, f))
	}
	if err := os.WriteFile(filepath.Join(task, "main.go"), []byte("package demo\nfunc EditedOnly() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	edited := call(cb, b, map[string]string{"query": "EditedOnly"})
	if edited.IsError || !strings.Contains(codeSymbolText(t, edited), "EditedOnly") {
		t.Fatalf("edited error=%v text=%q", edited.IsError, codeSymbolText(t, edited))
	}
	stale := call(cb, b, map[string]string{"query": "TaskOnly"})
	if stale.IsError || codeSymbolText(t, stale) != "" {
		t.Fatalf("stale search error=%v text=%q", stale.IsError, codeSymbolText(t, stale))
	}
	zero := call(cb, b, map[string]string{"query": "EditedOnly", "limit": "0"})
	if zero.IsError || codeSymbolText(t, zero) != "" {
		t.Fatalf("zero limit error=%v text=%q", zero.IsError, codeSymbolText(t, zero))
	}
	for _, args := range []map[string]string{{"query": "x", "type": "bogus"}, {"query": "x", "limit": "-1"}, {"query": "x", "limit": "bad"}, {"query": ""}} {
		r := call(cb, b, args)
		if !r.IsError {
			t.Fatalf("accepted unsupported args=%v output=%q", args, codeSymbolText(t, r))
		}
	}
	local, cl := connectCodeSymbolMCP(t, home, bundles, main, false)
	defer local.Close()
	result := call(cl, local, map[string]string{"query": "MainOnly"})
	if result.IsError || !strings.Contains(codeSymbolText(t, result), "MainOnly") {
		t.Fatalf("local search=%q err=%v", codeSymbolText(t, result), result.IsError)
	}
}

func TestAdhocCodeSearchMatchesPinnedWithoutHelperOrGit(t *testing.T) {
	binaryDir := pinnedBundleContractDirectory(t)
	binary := filepath.Join(binaryDir, bundledtools.FileName("agent-tools"))
	root, home := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "adhoc.go"), []byte("package fixture\nfunc AdhocNeedle() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := storage.Open(t.Context(), filepath.Join(t.TempDir(), "gateway.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.InsertProject(t.Context(), storage.Project{Ident: "demo", ChannelName: "demo", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	handler, err := gateway.NewHandler(store, "code-symbol-test-secret")
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(handler)
	defer host.Close()
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	if err := config.SaveClient(filepath.Join(home, ".amux", "config.yaml"), config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_CODE_SYMBOL_TEST_KEY"}); err != nil {
		t.Fatal(err)
	}
	for key, value := range map[string]string{"AGENT_TOOLS_STATE_DIR": filepath.Join(home, "tools-state"), "AGENT_MEMORY_DIR": filepath.Join(home, "memory-state"), "AGENT_TOOLS_NO_UPDATE": "1", "AGENT_MEMORY_NO_UPDATE": "1", "AGENT_MEMORY_GATEWAY_AUTO_SYNC": "false", "XDG_CONFIG_HOME": home, "XDG_DATA_HOME": home, "XDG_CACHE_HOME": home} {
		t.Setenv(key, value)
	}
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(binary, args...)
		cmd.Dir = root
		cmd.Env = append(pinnedBundleContractEnvironment(home), "XDG_CACHE_HOME="+home, "AGENT_MEMORY_GATEWAY_AUTO_SYNC=false")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("helper %v: %s %v", args, out, err)
		}
		return string(out)
	}
	run("index")
	expected := run("search", "--type=symbol", "AdhocNeedle")
	if !strings.Contains(expected, "AdhocNeedle") {
		t.Fatalf("pinned helper failed to index fixture: %q", expected)
	}
	session, ctx := connectCodeSymbolMCP(t, home, t.TempDir(), root, true)
	defer session.Close()
	for _, tc := range []struct{ kind, query, want string }{{"symbol", "AdhocNeedle", expected}, {"file", "adhoc.go", run("search", "--type=file", "adhoc.go")}} {
		raw, _ := json.Marshal(map[string]string{"query": tc.query, "type": tc.kind})
		r, err := session.CallTool(ctx, &sdk.CallToolParams{Name: "code_search", Arguments: json.RawMessage(raw)})
		if err != nil {
			t.Fatalf("adhoc %s call: %v", tc.kind, err)
		}
		if r.IsError || codeSymbolText(t, r) != tc.want {
			t.Fatalf("adhoc %s error=%v text=%q want=%q", tc.kind, r.IsError, codeSymbolText(t, r), tc.want)
		}
	}
	lookup, err := session.CallTool(ctx, &sdk.CallToolParams{Name: "code_symbol", Arguments: json.RawMessage(`{"name":"AdhocNeedle"}`)})
	if err != nil || lookup.IsError || !strings.Contains(codeSymbolText(t, lookup), "func AdhocNeedle()") {
		t.Fatalf("local symbol lookup=%+v err=%v", lookup, err)
	}
	otherRoot := t.TempDir()
	if err := os.WriteFile(filepath.Join(otherRoot, "adhoc.go"), []byte("package fixture\nfunc OtherNeedle() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	other, otherCtx := connectCodeSymbolMCP(t, home, t.TempDir(), otherRoot, true)
	defer other.Close()
	otherResult, err := other.CallTool(otherCtx, &sdk.CallToolParams{Name: "code_search", Arguments: json.RawMessage(`{"query":"Needle"}`)})
	if err != nil || otherResult.IsError || !strings.Contains(codeSymbolText(t, otherResult), "OtherNeedle") || strings.Contains(codeSymbolText(t, otherResult), "AdhocNeedle") {
		t.Fatalf("other local checkout=%+v err=%v", otherResult, err)
	}
	if err := os.WriteFile(filepath.Join(root, "adhoc.go"), []byte("package fixture\nfunc ChangedNeedle() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	changed, err := session.CallTool(ctx, &sdk.CallToolParams{Name: "code_search", Arguments: json.RawMessage(`{"query":"Needle"}`)})
	if err != nil || changed.IsError || !strings.Contains(codeSymbolText(t, changed), "ChangedNeedle") || strings.Contains(codeSymbolText(t, changed), "OtherNeedle") {
		t.Fatalf("changed local checkout=%+v err=%v", changed, err)
	}
}

func TestCodeSearchDoesNotFallbackOnAuthorizationOrRepositoryErrors(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git unavailable")
	}
	checkout, _ := symbolMCPWorktrees(t)
	bundle := t.TempDir()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	testfixture.CopyExecutable(t, executable, filepath.Join(bundle, bundledtools.FileName("agent-tools")))
	marker := filepath.Join(t.TempDir(), "helper-marker.json")
	t.Setenv("AMUX_BUNDLED_RUNNER_FIXTURE", "1")
	t.Setenv("AMUX_BUNDLED_RUNNER_FIXTURE_MARKER", marker)
	t.Setenv("AMUX_BUNDLED_RUNNER_FIXTURE_STDOUT", "unexpected helper output")
	runner := bundledToolRunner{OverrideDirectory: bundle, Directory: checkout}
	var spec bundledToolSpec
	for _, candidate := range bundledToolCatalog {
		if candidate.Name == "code_search" {
			spec = candidate
			break
		}
	}
	store, err := storage.Open(t.Context(), filepath.Join(t.TempDir(), "gateway.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	remote := "github.com/example/different"
	if err := store.InsertProject(t.Context(), storage.Project{Ident: "demo", ChannelName: "demo", Kind: "repo", CanonicalRemote: &remote}); err != nil {
		t.Fatal(err)
	}
	handler, err := gateway.NewHandler(store, "code-symbol-test-secret")
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(handler)
	defer host.Close()
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	authenticated, err := gatewayclient.New(host.URL, "code-symbol-test-secret", host.Client())
	if err != nil {
		t.Fatal(err)
	}
	forbidden, err := gatewayclient.New(host.URL, "incorrect", host.Client())
	if err != nil {
		t.Fatal(err)
	}
	closed := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	closedURL := closed.URL
	closedClient := closed.Client()
	closed.Close()
	offline, err := gatewayclient.New(closedURL, "fixture", closedClient)
	if err != nil {
		t.Fatal(err)
	}
	boundAdhoc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/projects" {
			_ = json.NewEncoder(w).Encode([]storage.ProjectOverview{{Project: storage.Project{Ident: "demo", Kind: "adhoc", CanonicalRemote: &remote}}})
			return
		}
		http.Error(w, "index forbidden", http.StatusForbidden)
	}))
	defer boundAdhoc.Close()
	boundClient, err := gatewayclient.New(boundAdhoc.URL, "fixture", boundAdhoc.Client())
	if err != nil {
		t.Fatal(err)
	}
	duplicateProjects := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/projects" {
			_ = json.NewEncoder(w).Encode([]storage.ProjectOverview{
				{Project: storage.Project{Ident: "demo", Kind: "adhoc"}},
				{Project: storage.Project{Ident: "demo", Kind: "repo", CanonicalRemote: &remote}},
			})
			return
		}
		http.Error(w, "unexpected index request", http.StatusInternalServerError)
	}))
	defer duplicateProjects.Close()
	duplicateClient, err := gatewayclient.New(duplicateProjects.URL, "fixture", duplicateProjects.Client())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, project string
		client        *gatewayclient.Client
		want          string
	}{
		{"unauthorized", "demo", forbidden, "load selected project"},
		{"unreachable", "demo", offline, "load selected project"},
		{"missing", "missing", authenticated, "not found"},
		{"duplicate project", "demo", duplicateClient, "ambiguous"},
		{"wrong repository", "demo", authenticated, "http 400"},
		{"adhoc with repository binding", "demo", boundClient, "http 403"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := callCodeSearch(t.Context(), tc.client, tc.project, runner, spec, json.RawMessage(`{"query":"Shared"}`))
			if err != nil || !result.IsError || len(result.Content) != 1 || !strings.Contains(strings.ToLower(result.Content[0].Text), tc.want) {
				t.Fatalf("result=%+v err=%v", result, err)
			}
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Fatalf("helper was invoked; marker stat=%v", err)
			}
		})
	}
}
