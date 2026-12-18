package mcp

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nitecon/amux/config"
)

func TestNativeKnowledgeReadSelectedCheckouts(t *testing.T) {
	main, task, git := checkoutTestWorktrees(t)
	stageImportedKnowledge(t, main, git[main])
	prepareKnowledgeReadCheckouts(t, main, task)
	api := checkoutTestGateway(t)
	a, ca := connectCheckoutMCP(t, api, main, git)
	defer a.Close()
	b, cb := connectCheckoutMCP(t, api, task, git)
	defer b.Close()
	checkNativeKnowledgeRead(t, a, ca, b, cb, task)
}

func TestNativeKnowledgeReadSelectedGitWorktrees(t *testing.T) {
	if os.Getenv("AMUX_INTEGRATION") != "1" {
		t.Skip("requires Git and stdio sessions")
	}
	main, _ := symbolMCPWorktrees(t)
	stageImportedKnowledge(t, main, nil)
	cmd := exec.Command("git", "-C", main, "add", "--", "knowledge/import")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("stage knowledge: %s (%v)", output, err)
	}
	api := checkoutTestGateway(t)
	home, bundles := t.TempDir(), t.TempDir()
	if err := config.SaveClient(filepath.Join(home, ".amux/config.yaml"), config.Client{GatewayEndpoint: api.Endpoint(), APIKeyEnv: "AMUX_CODE_SYMBOL_TEST_KEY"}); err != nil {
		t.Fatal(err)
	}
	session, sessionCtx := connectCodeSymbolMCP(t, home, bundles, main, true)
	call := &sdk.CallToolParams{Name: "knowledge_get", Arguments: json.RawMessage(`{"resource":"Observed fixture"}`)}
	result, err := session.CallTool(sessionCtx, call)
	if err != nil {
		t.Fatal(err)
	}
	if got := codeSymbolText(t, result); result.IsError || !strings.Contains(got, "Imported content.") {
		t.Fatalf("read staged knowledge: error=%v, content=%q", result.IsError, got)
	}
}

func prepareKnowledgeReadCheckouts(t *testing.T, main, task string) {
	t.Helper()
	writeCheckoutKnowledge(t, main, "Primary fixture", "Primary body.")
	writeCheckoutKnowledge(t, task, "Task fixture", "Task body.")
}

func writeCheckoutKnowledge(t *testing.T, dir, title, body string) {
	t.Helper()
	p := filepath.Join(dir, ".agents", "knowledge")
	if err := os.MkdirAll(p, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p, "a.md"), []byte("---\ntype: Service\ntitle: "+title+"\n---\n# "+title+"\n\n## Details\n"+body+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
}
func stageImportedKnowledge(t *testing.T, checkout string, repository *checkoutTestRepository) {
	t.Helper()
	const root = "knowledge/import/"
	const resource = root + "resources/1/"
	const body = "# Observed fixture\n\n## Details\nImported content.\n"
	cells := func(values ...any) []map[string]any {
		row := make([]map[string]any, 0, len(values))
		for _, value := range values {
			var kind string
			switch value.(type) {
			case string:
				kind = "text"
			case int:
				kind = "integer"
			case nil:
				kind = "null"
			default:
				t.Fatalf("unsupported import cell %T", value)
			}
			row = append(row, map[string]any{"type": kind, "value": value})
		}
		return row
	}
	table := func(columns []string, values ...any) map[string]any {
		return map[string]any{"columns": columns, "rows": [][]map[string]any{cells(values...)}}
	}
	manifest, err := json.Marshal(map[string]any{
		"source_namespace": "fixture", "source_project": "source", "destination_project": "demo",
		"source_sha256": strings.Repeat("a", 64), "excluded": map[string]int{},
		"step": 2, "total": 2, "complete": true,
	})
	if err != nil {
		t.Fatal(err)
	}
	current, err := json.Marshal(map[string]any{"active_version_id": 11, "tables": map[string]any{
		"resources": table(
			[]string{"id", "project_id", "namespace", "external_id", "canonical_uri", "kind", "title", "description", "origin_kind", "origin_id", "authority", "status", "stale_after", "current_version_id"},
			1, "source", "okf", "observed", "okf://source/observed", "Service", "Observed fixture", nil, "local-derived", "okf-observe", "derived", "stable", nil, 11),
		"resource_versions": table(
			[]string{"id", "resource_id", "body", "raw_metadata"},
			11, 1, body, "type: Service\ntitle: Observed fixture\n"),
		"edges": table(
			[]string{"id", "src_resource_id", "dst_resource_id", "dst_ref", "relation", "confidence", "source_resource_id", "source_version_id", "start_line"},
			2, 1, nil, "external:fixture", "uses", "extracted", 1, 11, nil),
	}})
	if err != nil {
		t.Fatal(err)
	}
	for path, data := range map[string][]byte{root + "manifest.json": manifest, resource + "current.json": current, resource + "body.md": []byte(body)} {
		name := filepath.Join(checkout, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, data, 0600); err != nil {
			t.Fatal(err)
		}
		if repository != nil {
			repository.staged[path] = data
		}
	}
}

func checkNativeKnowledgeRead(t *testing.T, a *sdk.ClientSession, ca context.Context, b *sdk.ClientSession, cb context.Context, task string) {
	t.Helper()
	call := func(session *sdk.ClientSession, callctx context.Context, name string, args map[string]any) *sdk.CallToolResult {
		t.Helper()
		raw, _ := json.Marshal(args)
		result, err := session.CallTool(callctx, &sdk.CallToolParams{Name: name, Arguments: json.RawMessage(raw)})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	for _, tc := range []struct {
		s    *sdk.ClientSession
		c    context.Context
		name string
		args map[string]any
		want string
	}{
		{a, ca, "knowledge_get", map[string]any{"resource": "Observed fixture"}, "Imported content."},
		{a, ca, "knowledge_graph", map[string]any{"resource": "okf://source/observed"}, "external:fixture"},
		{a, ca, "code_read", map[string]any{"file": "okf://source/observed"}, "type: Service"},
		{a, ca, "doc_section", map[string]any{"file": "Observed fixture", "section": "Details"}, "Imported content."},
		{b, cb, "knowledge_get", map[string]any{"resource": "Task fixture"}, "Task body."},
		{b, cb, "doc_outline", map[string]any{"file": "Task fixture"}, "## Details"},
		{b, cb, "code_read", map[string]any{"file": "repo://github.com/example/demo/main.go"}, "return \"task\""},
		{b, cb, "knowledge_get", map[string]any{"resource": "okf://github.com/example/demo/okf-synth/code/main.go.md"}, "main.go"},
	} {
		r := call(tc.s, tc.c, tc.name, tc.args)
		got := codeSymbolText(t, r)
		if r.IsError || !strings.Contains(got, tc.want) {
			t.Fatalf("%s: %q error=%v", tc.name, got, r.IsError)
		}
	}
	if r := call(b, cb, "knowledge_get", map[string]any{"resource": "Observed fixture"}); !r.IsError {
		t.Fatalf("other checkout leaked imported resource: %q", codeSymbolText(t, r))
	}
	writeCheckoutKnowledge(t, task, "Changed task", "Changed body.")
	r := call(b, cb, "code_read", map[string]any{"file": "Changed task"})
	if r.IsError || !strings.Contains(codeSymbolText(t, r), "Changed body.") {
		t.Fatalf("fresh read: %q", codeSymbolText(t, r))
	}
	if err := os.WriteFile(filepath.Join(task, "Changed task"), []byte("physical priority\n"), 0600); err != nil {
		t.Fatal(err)
	}
	r = call(b, cb, "code_read", map[string]any{"file": "Changed task"})
	if r.IsError || codeSymbolText(t, r) != "physical priority\n" {
		t.Fatalf("file priority: %q", codeSymbolText(t, r))
	}
}
