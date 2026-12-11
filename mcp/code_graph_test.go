package mcp

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/testfixture"
)

func TestNativeCodeGraphUsesSelectedWorktreesWithoutHelpers(t *testing.T) {
	ctx := t.Context()
	main, task := symbolMCPWorktrees(t)
	write := func(dir, target string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package demo\nfunc Foo() { "+target+"() }\nfunc "+target+"() {}\nfunc Incoming() { Foo() }\nfunc MissingOnly() { MissingCall() }\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(main, "MainOnly")
	write(task, "TaskOnly")
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "gateway.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	remote := "github.com/example/demo"
	if err := store.InsertProject(ctx, storage.Project{Ident: "demo", ChannelName: "demo", Kind: "repo", CanonicalRemote: &remote}); err != nil {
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
	if err := config.SaveClient(filepath.Join(home, ".amux", "config.yaml"), config.Client{GatewayEndpoint: server.URL, APIKeyEnv: "AMUX_CODE_SYMBOL_TEST_KEY"}); err != nil {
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
	local, localCtx := connectCodeSymbolMCP(t, home, bundles, main, false)
	defer local.Close()
	localGraph := call(localCtx, local, map[string]string{"resource": "Local call reference"})
	if localGraph.IsError || !strings.Contains(codeSymbolText(t, localGraph), ".agents/knowledge/calls.md") {
		t.Fatalf("local graph=%q err=%v", codeSymbolText(t, localGraph), localGraph.IsError)
	}
	cmd := exec.Command("git", "-C", main, "remote", "set-url", "origin", "https://github.com/foreign/repo")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("change fixture origin: %s: %v", out, err)
	}
	if result := call(ca, a, map[string]string{"resource": uri}); !result.IsError {
		t.Fatalf("wrong repository accepted: %q", codeSymbolText(t, result))
	}
}

func TestCodeGraphAuthoredResourceUsesHelper(t *testing.T) {
	dir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	testfixture.CopyExecutable(t, exe, filepath.Join(dir, bundledToolFileName("agent-tools")))
	marker := filepath.Join(t.TempDir(), "marker.json")
	t.Setenv("AMUX_BUNDLED_RUNNER_FIXTURE", "1")
	t.Setenv("AMUX_BUNDLED_RUNNER_FIXTURE_MARKER", marker)
	t.Setenv("AMUX_BUNDLED_RUNNER_FIXTURE_STDOUT", "authored graph")
	result, err := (bundledToolRunner{OverrideDirectory: dir, Directory: t.TempDir()}).Call(t.Context(), "knowledge_graph", json.RawMessage(`{"resource":"Authored title","depth":"2","direction":"in","limit":"3"}`))
	if err != nil || result.IsError || len(result.Content) != 1 || result.Content[0].Text != "authored graph" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	record := readBundledRunnerFixtureRecord(t, marker)
	if !reflect.DeepEqual(record.Args, []string{"graph", "--depth=2", "--direction=in", "--limit=3", "--", "Authored title"}) {
		t.Fatalf("args=%q", record.Args)
	}
}
