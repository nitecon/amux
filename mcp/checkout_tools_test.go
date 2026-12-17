package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/testfixture"
	"github.com/nitecon/amux/tools"
	"github.com/nitecon/amux/worker"
	"github.com/nitecon/amux/worker/identity/agent"
)

func TestNativeCodeGraphUsesSelectedWorktreesWithoutHelpers(t *testing.T) {
	main, task, git := checkoutTestWorktrees(t)
	write := func(dir, target string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package demo\nfunc Foo() { "+target+"() }\nfunc "+target+"() {}\nfunc Incoming() { Foo() }\nfunc MissingOnly() { MissingCall() }\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(main, "MainOnly")
	write(task, "TaskOnly")
	api := checkoutTestGateway(t)
	a, ca := connectCheckoutMCP(t, api, main, git)
	defer a.Close()
	b, cb := connectCheckoutMCP(t, api, task, git)
	defer b.Close()
	list, err := a.ListTools(ca, nil)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, tool := range list.Tools {
		if tool.Name == "knowledge_graph" {
			found = true
			if !strings.Contains(tool.Description, "authored, imported, synthesized") {
				t.Fatalf("description %q", tool.Description)
			}
		}
	}
	if !found {
		t.Fatal("missing native graph")
	}
	refsFound := false
	for _, tool := range list.Tools {
		if tool.Name == "knowledge_refs" {
			refsFound = true
			raw, err := json.Marshal(tool.InputSchema)
			if err != nil {
				t.Fatal(err)
			}
			var schema struct {
				Properties map[string]any `json:"properties"`
				Required   []string       `json:"required"`
			}
			if err = json.Unmarshal(raw, &schema); err != nil || len(schema.Properties) != 1 || schema.Properties["resource"] == nil || !reflect.DeepEqual(schema.Required, []string{"resource"}) {
				t.Fatalf("refs schema %s: %v", raw, err)
			}
		}
	}
	if !refsFound {
		t.Fatal("missing native refs")
	}
	call := func(ctx context.Context, s *sdk.ClientSession, args map[string]string) *sdk.CallToolResult {
		t.Helper()
		raw, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		r, err := s.CallTool(ctx, &sdk.CallToolParams{Name: "knowledge_graph", Arguments: json.RawMessage(raw)})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	uri := "symbol://github.com/example/demo/main.go#Foo:fn"
	callRefs := func(ctx context.Context, session *sdk.ClientSession, resource string) *sdk.CallToolResult {
		t.Helper()
		raw, err := json.Marshal(map[string]string{"resource": resource})
		if err != nil {
			t.Fatal(err)
		}
		result, err := session.CallTool(ctx, &sdk.CallToolParams{Name: "knowledge_refs", Arguments: json.RawMessage(raw)})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	for _, tc := range []struct {
		ctx          context.Context
		s            *sdk.ClientSession
		want, absent string
	}{{ca, a, "MainOnly", "TaskOnly"}, {cb, b, "TaskOnly", "MainOnly"}} {
		r := call(tc.ctx, tc.s, map[string]string{"resource": uri})
		text := codeSymbolText(t, r)
		if r.IsError || !strings.Contains(text, tc.want) || strings.Contains(text, tc.absent) {
			t.Fatalf("graph error=%v text=%q", r.IsError, text)
		}
		refs := callRefs(tc.ctx, tc.s, uri)
		refsText := codeSymbolText(t, refs)
		if refs.IsError || !strings.Contains(refsText, tc.want) || strings.Contains(refsText, tc.absent) || !strings.Contains(refsText, "Incoming") {
			t.Fatalf("refs error=%v text=%q", refs.IsError, refsText)
		}
	}
	unresolved := callRefs(ca, a, "symbol://github.com/example/demo/main.go#MissingOnly:fn")
	if text := codeSymbolText(t, unresolved); unresolved.IsError || !strings.Contains(text, "?MissingCall") {
		t.Fatalf("unresolved refs: error=%v text=%q", unresolved.IsError, text)
	}
	refsDefault := callRefs(ca, a, uri)
	graphCalls := call(ca, a, map[string]string{"resource": uri, "relation": "calls", "direction": "both", "depth": "1", "limit": "100"})
	if refsDefault.IsError || graphCalls.IsError || codeSymbolText(t, refsDefault) != codeSymbolText(t, graphCalls) {
		t.Fatalf("refs options differ from calls graph: refs=%q graph=%q", codeSymbolText(t, refsDefault), codeSymbolText(t, graphCalls))
	}
	for _, tc := range []struct{ direction, want, absent string }{{"out", "MainOnly", "Incoming"}, {"in", "Incoming", "MainOnly"}} {
		result := call(ca, a, map[string]string{"resource": uri, "relation": "calls", "direction": tc.direction})
		text := codeSymbolText(t, result)
		if result.IsError || !strings.Contains(text, tc.want) || strings.Contains(text, tc.absent) {
			t.Fatalf("direction %s: error=%v text=%q", tc.direction, result.IsError, text)
		}
	}
	for _, tc := range []struct {
		limit     string
		wantLines int
	}{{"0", 0}, {"1", 1}} {
		result := call(ca, a, map[string]string{"resource": uri, "relation": "calls", "limit": tc.limit})
		text := codeSymbolText(t, result)
		if result.IsError || strings.Count(text, "d1 ") != tc.wantLines {
			t.Fatalf("limit %s: error=%v text=%q", tc.limit, result.IsError, text)
		}
	}
	callTyped := func(args map[string]any) *sdk.CallToolResult {
		t.Helper()
		raw, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		result, err := a.CallTool(ca, &sdk.CallToolParams{Name: "knowledge_graph", Arguments: json.RawMessage(raw)})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	typed := callTyped(map[string]any{"resource": uri, "direction": "out", "depth": 1, "limit": 1})
	if text := codeSymbolText(t, typed); typed.IsError || !strings.Contains(text, "MainOnly") || strings.Count(text, "d1 ") != 1 {
		t.Fatalf("integer graph options: error=%v text=%q", typed.IsError, text)
	}
	defaults := call(ca, a, map[string]string{"resource": uri})
	nulls := callTyped(map[string]any{"resource": uri, "relation": nil, "direction": nil, "depth": nil, "limit": nil})
	if nulls.IsError || codeSymbolText(t, nulls) != codeSymbolText(t, defaults) {
		t.Fatalf("null defaults: error=%v text=%q", nulls.IsError, codeSymbolText(t, nulls))
	}
	for _, name := range []string{"depth", "limit"} {
		result := callTyped(map[string]any{"resource": uri, name: 1.5})
		if !result.IsError {
			t.Fatalf("fractional %s accepted: %q", name, codeSymbolText(t, result))
		}
	}
	write(task, "EditedOnly")
	refsEdited := callRefs(cb, b, uri)
	if text := codeSymbolText(t, refsEdited); refsEdited.IsError || !strings.Contains(text, "EditedOnly") || strings.Contains(text, "TaskOnly") {
		t.Fatalf("edited refs error=%v text=%q", refsEdited.IsError, text)
	}
	r := call(cb, b, map[string]string{"resource": uri, "relation": "calls", "depth": "1"})
	if r.IsError || !strings.Contains(codeSymbolText(t, r), "EditedOnly") || strings.Contains(codeSymbolText(t, r), "TaskOnly") {
		t.Fatalf("edited graph: %v %q", r.IsError, codeSymbolText(t, r))
	}
	file := call(ca, a, map[string]string{"resource": "repo://github.com/example/demo/main.go"})
	if file.IsError || !strings.Contains(codeSymbolText(t, file), "repo://github.com/example/demo/main.go") {
		t.Fatalf("file graph: %v %q", file.IsError, codeSymbolText(t, file))
	}
	foreign := call(ca, a, map[string]string{"resource": "symbol://github.com/foreign/repo/main.go#Foo:fn"})
	if text := codeSymbolText(t, foreign); !foreign.IsError || !strings.Contains(text, "not found") || strings.Contains(text, "agent-tools index") {
		t.Fatalf("foreign resource: error=%v text=%q", foreign.IsError, text)
	}
	if r := callRefs(ca, a, "symbol://github.com/foreign/repo/main.go#Foo:fn"); !r.IsError {
		t.Fatalf("foreign refs accepted: %q", codeSymbolText(t, r))
	}
	missing, missingErr := a.CallTool(ca, &sdk.CallToolParams{Name: "knowledge_refs", Arguments: json.RawMessage(`{}`)})
	if missingErr == nil && !missing.IsError {
		t.Fatal("refs accepted missing resource")
	}
	for _, args := range []map[string]string{{"resource": uri, "depth": "-1"}, {"resource": uri, "limit": "-1"}, {"resource": uri, "limit": "bad"}, {"resource": uri, "direction": "invalid"}, {"resource": uri, "extra": "x"}, {"resource": "Some authored title"}} {
		if r := call(ca, a, args); !r.IsError {
			t.Fatalf("accepted %v: %q", args, codeSymbolText(t, r))
		}
	}
	if r := callRefs(ca, a, "Some authored title"); !r.IsError || !strings.Contains(codeSymbolText(t, r), "not found") {
		t.Fatalf("authored refs=%+v", r)
	}
	if err := os.MkdirAll(filepath.Join(main, ".agents", "knowledge"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(main, ".agents", "knowledge", "calls.md"), []byte("---\ntype: Runbook\ntitle: Local call reference\n---\n# Local call reference\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if r := callRefs(ca, a, "Local call reference"); r.IsError || !strings.Contains(codeSymbolText(t, r), ".agents/knowledge/calls.md") {
		t.Fatalf("authored name refs=%q error=%v", codeSymbolText(t, r), r.IsError)
	}
	local, localCtx := connectCheckoutMCP(t, nil, main, git)
	defer local.Close()
	localGraph := call(localCtx, local, map[string]string{"resource": "Local call reference"})
	if localGraph.IsError || !strings.Contains(codeSymbolText(t, localGraph), ".agents/knowledge/calls.md") {
		t.Fatalf("local graph=%q err=%v", codeSymbolText(t, localGraph), localGraph.IsError)
	}
	git[main].origin = "https://github.com/foreign/repo"
	if result := call(ca, a, map[string]string{"resource": uri}); !result.IsError {
		t.Fatalf("wrong repository accepted: %q", codeSymbolText(t, result))
	}
}

func TestNativeCodeSearchUsesSelectedWorktreesWithoutHelpers(t *testing.T) {

	main, task, git := checkoutTestWorktrees(t)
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
	api := checkoutTestGateway(t)
	a, ca := connectCheckoutMCP(t, api, main, git)
	defer a.Close()
	b, cb := connectCheckoutMCP(t, api, task, git)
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
	local, cl := connectCheckoutMCP(t, nil, main, git)
	defer local.Close()
	result := call(cl, local, map[string]string{"query": "MainOnly"})
	if result.IsError || !strings.Contains(codeSymbolText(t, result), "MainOnly") {
		t.Fatalf("local search=%q err=%v", codeSymbolText(t, result), result.IsError)
	}
}

func TestAdhocCodeSearchMatchesPinnedWithoutHelperOrGit(t *testing.T) {
	binaryDir := pinnedBundleContractDirectory(t)
	binary := filepath.Join(binaryDir, bundledToolFileName("agent-tools"))
	root, home := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "adhoc.go"), []byte("package fixture\nfunc AdhocNeedle() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := openMCPFixture(t.Context(), filepath.Join(t.TempDir(), "gateway.sqlite"))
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
	checkout, _, git := checkoutTestWorktrees(t)
	bundle := t.TempDir()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	testfixture.CopyExecutable(t, executable, filepath.Join(bundle, bundledToolFileName("agent-tools")))
	marker := filepath.Join(t.TempDir(), "helper-marker.json")
	t.Setenv("AMUX_BUNDLED_RUNNER_FIXTURE", "1")
	t.Setenv("AMUX_BUNDLED_RUNNER_FIXTURE_MARKER", marker)
	t.Setenv("AMUX_BUNDLED_RUNNER_FIXTURE_STDOUT", "unexpected helper output")
	var spec bundledToolSpec
	for _, candidate := range bundledToolCatalog {
		if candidate.Name == "code_search" {
			spec = candidate
			break
		}
	}
	store, err := openMCPFixture(t.Context(), filepath.Join(t.TempDir(), "gateway.sqlite"))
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
			result, err := callCodeSearch(t.Context(), tools.CheckoutTools{Git: git}, tc.client, tc.project, checkout, spec, json.RawMessage(`{"query":"Shared"}`))
			if err != nil || !result.IsError || len(result.Content) != 1 || !strings.Contains(strings.ToLower(result.Content[0].Text), tc.want) {
				t.Fatalf("result=%+v err=%v", result, err)
			}
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Fatalf("helper was invoked; marker stat=%v", err)
			}
		})
	}
}

func TestNativeCodeSymbolMCPUsesBoundCheckoutWithoutHelpers(t *testing.T) {
	root, task, git := checkoutTestWorktrees(t)
	api := checkoutTestGateway(t)
	mainSession, mainCtx := connectCheckoutMCP(t, api, root, git)
	tools, err := mainSession.ListTools(mainCtx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var schema map[string]any
	var description string
	for _, tool := range tools.Tools {
		if tool.Name == "code_symbol" {
			description = tool.Description
			inputSchema, err := json.Marshal(tool.InputSchema)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(inputSchema, &schema); err != nil {
				t.Fatal(err)
			}
		}
	}
	if schema == nil {
		t.Fatal("helper-free gateway-bound MCP did not expose code_symbol")
	}
	if !strings.Contains(description, "selected checkout") {
		t.Fatalf("code_symbol description=%q, want bound lookup and local file contract", description)
	}
	props, ok := schema["properties"].(map[string]any)
	if !ok || props["name"] == nil || props["file"] == nil {
		t.Fatalf("code_symbol schema properties=%v, want required name and optional file", schema["properties"])
	}
	required, ok := schema["required"].([]any)
	if !ok || len(required) != 1 || required[0] != "name" {
		t.Fatalf("code_symbol required=%v, want only name", schema["required"])
	}

	result := callCodeSymbolMCP(t, mainCtx, mainSession, map[string]string{"name": "Shared"})
	if result.IsError || !strings.Contains(codeSymbolText(t, result), `return "main"`) {
		t.Fatalf("main checkout code_symbol result error=%v text=%q", result.IsError, codeSymbolText(t, result))
	}
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package demo\nfunc Shared() string { return \"edited\" }\n"), 0600); err != nil {
		t.Fatal(err)
	}
	result = callCodeSymbolMCP(t, mainCtx, mainSession, map[string]string{"name": "Shared"})
	if result.IsError || !strings.Contains(codeSymbolText(t, result), `return "edited"`) {
		t.Fatalf("edited main checkout result error=%v text=%q", result.IsError, codeSymbolText(t, result))
	}
	missing := callCodeSymbolMCP(t, mainCtx, mainSession, map[string]string{"name": "MissingFromCheckout"})
	if !missing.IsError || !strings.Contains(codeSymbolText(t, missing), "not found in current checkout") || strings.Contains(codeSymbolText(t, missing), "agent-tools index") {
		t.Fatalf("missing symbol result error=%v text=%q", missing.IsError, codeSymbolText(t, missing))
	}
	mainSession.Close()
	taskSession, taskCtx := connectCheckoutMCP(t, api, task, git)
	result = callCodeSymbolMCP(t, taskCtx, taskSession, map[string]string{"name": "Shared"})
	if result.IsError || !strings.Contains(codeSymbolText(t, result), `return "task"`) {
		t.Fatalf("task checkout result error=%v text=%q", result.IsError, codeSymbolText(t, result))
	}

	taskSession.Close()
	localSession, localCtx := connectCheckoutMCP(t, nil, root, git)
	result = callCodeSymbolMCP(t, localCtx, localSession, map[string]string{"name": "Shared", "file": "main.go"})
	if result.IsError || !strings.Contains(codeSymbolText(t, result), `return "edited"`) {
		t.Fatalf("local explicit-file result error=%v text=%q", result.IsError, codeSymbolText(t, result))
	}
	localMissingFile := callCodeSymbolMCP(t, localCtx, localSession, map[string]string{"name": "Shared"})
	if localMissingFile.IsError || !strings.Contains(codeSymbolText(t, localMissingFile), `return "edited"`) {
		t.Fatalf("local missing-file result error=%v text=%q", localMissingFile.IsError, codeSymbolText(t, localMissingFile))
	}
}

type checkoutTestRepository struct {
	origin string
	staged map[string][]byte
}

type checkoutTestGit map[string]*checkoutTestRepository

var openMCPFixture = testfixture.CloneDatabase(storage.Open)

func (git checkoutTestGit) repository(ctx context.Context, directory string) (*checkoutTestRepository, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	checkout, err := projectid.FromParts(directory, "")
	if err != nil {
		return nil, err
	}
	repo := git[checkout.Directory]
	if repo == nil {
		return nil, fmt.Errorf("no fixture checkout at %s", directory)
	}
	return repo, nil
}

func (git checkoutTestGit) Resolve(ctx context.Context, directory string) (projectid.Identity, error) {
	repo, err := git.repository(ctx, directory)
	if err != nil {
		return projectid.Identity{}, err
	}
	return projectid.FromParts(directory, repo.origin)
}

func (git checkoutTestGit) Observe(ctx context.Context, directory string, args ...string) (string, error) {
	repo, err := git.repository(ctx, directory)
	if err != nil {
		return "", err
	}
	switch {
	case slices.Equal(args, []string{"remote", "get-url", "origin"}):
		return repo.origin + "\n", nil
	case slices.Equal(args, []string{"rev-parse", "HEAD"}):
		return strings.Repeat("a", 40) + "\n", nil
	default:
		return "", fmt.Errorf("unexpected Git observation %q", args)
	}
}

func (git checkoutTestGit) ReadIndex(ctx context.Context, directory string, args ...string) ([]byte, error) {
	repo, err := git.repository(ctx, directory)
	if err != nil {
		if ctx.Err() == nil && len(git) == 0 && slices.Equal(args, []string{"ls-files", "-z", "--cached", "--", "."}) {
			return nil, &exec.ExitError{Stderr: []byte("fatal: not a git repository")}
		}
		return nil, err
	}
	if slices.Equal(args, []string{"ls-files", "-z", "--cached", "--", "."}) {
		names := make([]string, 0, len(repo.staged))
		for name := range repo.staged {
			names = append(names, name+"\x00")
		}
		sort.Strings(names)
		return []byte(strings.Join(names, "")), nil
	}
	if len(args) == 2 && args[0] == "show" {
		if name, ok := strings.CutPrefix(args[1], ":./"); ok {
			if data, exists := repo.staged[name]; exists {
				return data, nil
			}
		}
	}
	return nil, fmt.Errorf("unexpected Git index read %q", args)
}

func checkoutTestWorktrees(t *testing.T) (string, string, checkoutTestGit) {
	t.Helper()
	paths := make([]string, 0, 2)
	git := checkoutTestGit{}
	for _, branch := range []string{"main", "task"} {
		dir, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		body := fmt.Sprintf("package demo\nfunc Shared() string { return %q }\n", branch)
		if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		git[dir] = &checkoutTestRepository{origin: "https://github.com/example/demo", staged: map[string][]byte{"main.go": []byte(body)}}
		paths = append(paths, dir)
	}
	return paths[0], paths[1], git
}

func checkoutTestGateway(t *testing.T) *gatewayclient.Client {
	t.Helper()
	ctx := t.Context()
	store, err := openMCPFixture(ctx, filepath.Join(t.TempDir(), "gateway.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	remote := "github.com/example/demo"
	if err := store.InsertProject(ctx, storage.Project{Ident: "demo", ChannelName: "demo", Kind: "repo", CanonicalRemote: &remote}); err != nil {
		t.Fatal(err)
	}
	handler, err := gateway.NewHandler(store, "code-symbol-test-secret")
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(handler)
	t.Cleanup(host.Close)
	t.Cleanup(func() {
		_ = handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	})
	client, err := gatewayclient.New(host.URL, "code-symbol-test-secret", host.Client())
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func connectCheckoutMCP(t *testing.T, api *gatewayclient.Client, directory string, git checkoutTestGit) (*sdk.ClientSession, context.Context) {
	t.Helper()
	t.Setenv("AMUX_DESKTOP_GUIDANCE", "")
	ctx := t.Context()
	binding := worker.HandoffBinding{
		Project: "demo", ConversationID: "aaaaaaaa-0000-4000-8000-000000000001", Directory: directory,
		Owner: agent.Origin{
			SessionID: "aaaaaaaa-0000-4000-8000-000000000002", InstanceID: "aaaaaaaa-0000-4000-8000-000000000003",
			Provider: "codex", OS: "linux",
		},
	}
	if api == nil {
		binding.Project = ""
		binding.Owner = agent.Origin{}
	}
	serverTransport, clientTransport := sdk.NewInMemoryTransports()
	done := make(chan error, 1)
	catalog := mcpToolsWithCheckout(ctx, api, binding, directory, "", nil, false, tools.CheckoutTools{Git: git})
	go func() { done <- serveCatalog(ctx, serverTransport, catalog) }()
	t.Cleanup(func() {
		if err := <-done; err != nil {
			t.Errorf("serve MCP checkout fixture: %v", err)
		}
	})
	client := sdk.NewClient(&sdk.Implementation{Name: "amux-checkout-test", Version: "1"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session, ctx
}
func symbolMCPWorktrees(t *testing.T) (string, string) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "main")
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	git := func(directory string, args ...string) {
		t.Helper()
		command := exec.Command("git", append([]string{"-C", directory}, args...)...)
		command.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid", "GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid")
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s (%v)", args, output, err)
		}
	}
	git(root, "init", "-q")
	git(root, "config", "user.name", "Fixture")
	git(root, "config", "user.email", "fixture@example.invalid")
	git(root, "remote", "add", "origin", "https://github.com/example/demo")
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package demo\nfunc Shared() string { return \"main\" }\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git(root, "add", ".")
	git(root, "commit", "-qm", "main fixture")
	task := filepath.Join(t.TempDir(), "task")
	git(root, "worktree", "add", "-qb", "task", task, "HEAD")
	if err := os.WriteFile(filepath.Join(task, "main.go"), []byte("package demo\nfunc Shared() string { return \"task\" }\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return root, task
}

func connectCodeSymbolMCP(t *testing.T, home, bundleDirectory, directory string, native bool) (*sdk.ClientSession, context.Context) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestMCPCodeSymbolProcess$")
	command.Dir = home
	values := map[string]string{
		"AMUX_MCP_CODE_SYMBOL_PROCESS":   "1",
		"AMUX_MCP_CODE_SYMBOL_DIRECTORY": directory,
		"AMUX_MCP_CODE_SYMBOL_NATIVE":    "",
		"AMUX_BUNDLED_DIR":               bundleDirectory,
		"HOME":                           home,
		"USERPROFILE":                    home,
		"AMUX_CODE_SYMBOL_TEST_KEY":      "code-symbol-test-secret",
	}
	if native {
		values["AMUX_MCP_CODE_SYMBOL_NATIVE"] = "1"
	}
	command.Env = codeSymbolTestEnvironment(values)
	client := sdk.NewClient(&sdk.Implementation{Name: "amux-code-symbol-test", Version: "1"}, nil)
	session, err := client.Connect(ctx, &sdk.CommandTransport{Command: command}, nil)
	if err != nil {
		cancel()
		t.Fatalf("connect helper-free MCP for %s: %v", directory, err)
	}
	t.Cleanup(func() { _ = session.Close(); cancel() })
	return session, ctx
}

func callCodeSymbolMCP(t *testing.T, ctx context.Context, session *sdk.ClientSession, args map[string]string) *sdk.CallToolResult {
	t.Helper()
	data, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	result, err := session.CallTool(ctx, &sdk.CallToolParams{Name: "code_symbol", Arguments: json.RawMessage(data)})
	if err != nil {
		t.Fatalf("call code_symbol: %v", err)
	}
	return result
}

func codeSymbolText(t *testing.T, result *sdk.CallToolResult) string {
	t.Helper()
	if len(result.Content) != 1 {
		t.Fatalf("code_symbol returned %d content blocks", len(result.Content))
	}
	content, ok := result.Content[0].(*sdk.TextContent)
	if !ok {
		t.Fatalf("code_symbol content type is %T, want text", result.Content[0])
	}
	return content.Text
}

func codeSymbolTestEnvironment(values map[string]string) []string {
	blocked := map[string]bool{
		"AMUX_MCP_PROCESS_TEST": true, "AMUX_MCP_CODE_SYMBOL_PROCESS": true,
		"AMUX_MCP_CODE_SYMBOL_DIRECTORY": true, "AMUX_MCP_CODE_SYMBOL_NATIVE": true,
		"AMUX_BUNDLED_DIR": true, "HOME": true, "USERPROFILE": true,
		"AMUX_CODE_SYMBOL_TEST_KEY": true,
	}
	env := make([]string, 0, len(os.Environ())+len(values))
	for _, item := range os.Environ() {
		key, _, _ := strings.Cut(item, "=")
		if !blocked[key] {
			env = append(env, item)
		}
	}
	for key, value := range values {
		env = append(env, key+"="+value)
	}
	return env
}

func TestMCPCodeSymbolProcess(t *testing.T) {
	if os.Getenv("AMUX_MCP_CODE_SYMBOL_PROCESS") != "1" {
		return
	}
	directory := os.Getenv("AMUX_MCP_CODE_SYMBOL_DIRECTORY")
	native := os.Getenv("AMUX_MCP_CODE_SYMBOL_NATIVE") == "1"
	binding := Binding{Directory: &directory, Native: native}
	if native {
		binding.Project = "demo"
		binding.ConversationID = "aaaaaaaa-0000-4000-8000-000000000001"
		binding.Origin.SessionID = "aaaaaaaa-0000-4000-8000-000000000002"
		binding.Origin.InstanceID = "aaaaaaaa-0000-4000-8000-000000000003"
		binding.Origin.Provider = "codex"
		binding.Origin.OS = "linux"
	}
	if err := Start(context.Background(), &sdk.StdioTransport{}, binding); err != nil {
		_, _ = os.Stderr.WriteString(err.Error() + "\n")
		os.Exit(1)
	}
	os.Exit(0)
}

func TestMCPSelectedDirectoryUsesFilesystemTarget(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix component-order semantics")
	}
	root, home := t.TempDir(), t.TempDir()
	if err := config.SaveClient(filepath.Join(home, ".amux", "config.yaml"), config.Client{GatewayEndpoint: "https://gateway.example", APIKeyEnv: "AMUX_CODE_SYMBOL_TEST_KEY"}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"selected", "actual/sub"} {
		if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(path)), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for name, body := range map[string]string{"selected/marker.txt": "wrong checkout\n", "actual/marker.txt": "selected target\n"} {
		if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(name)), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(root, "actual", "sub"), filepath.Join(root, "selected", "alias")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	session, ctx := connectCodeSymbolMCP(t, home, t.TempDir(), filepath.Join(root, "selected")+"/alias/..", false)
	defer session.Close()
	result, err := session.CallTool(ctx, &sdk.CallToolParams{Name: "code_read", Arguments: json.RawMessage(`{"file":"marker.txt"}`)})
	if err != nil {
		t.Fatal(err)
	}
	text := codeSymbolText(t, result)
	if result.IsError || text != "selected target\n" {
		t.Fatalf("text=%q error=%v", text, result.IsError)
	}
}
