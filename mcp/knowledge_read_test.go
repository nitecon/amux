package mcp

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/tools"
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
		t.Skip("requires a real Git import and stdio sessions")
	}
	ctx := t.Context()
	main, _ := symbolMCPWorktrees(t)
	sourcePath := filepath.Join(t.TempDir(), "source.sqlite")
	db, err := sql.Open("sqlite", sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TABLE schema_migrations(version INTEGER,applied_at INTEGER);
CREATE TABLE resources(id INTEGER,project_id TEXT,namespace TEXT,external_id TEXT,canonical_uri TEXT,kind TEXT,title TEXT,description TEXT,origin_kind TEXT,origin_id TEXT,authority TEXT,status TEXT,stale_after TEXT,current_version_id INTEGER,created_at INTEGER,updated_at INTEGER,metadata_json TEXT);
CREATE TABLE resource_versions(id INTEGER,resource_id INTEGER,revision TEXT,source_format TEXT,media_type TEXT,body,raw_metadata TEXT,content_hash TEXT,generated_by TEXT,generated_at TEXT,indexed_at INTEGER);
CREATE TABLE content_segments(id INTEGER,resource_version_id INTEGER,ordinal INTEGER,title TEXT,heading_path TEXT,text TEXT,start_line INTEGER,end_line INTEGER,start_byte INTEGER,end_byte INTEGER,token_count INTEGER,content_hash TEXT,metadata_json TEXT);
CREATE TABLE edges(id INTEGER,src_resource_id INTEGER,dst_resource_id INTEGER,dst_ref TEXT,relation TEXT,confidence TEXT,extractor TEXT,source_resource_id INTEGER,source_version_id INTEGER,start_line INTEGER,end_line INTEGER,start_byte INTEGER,end_byte INTEGER,content_hash TEXT,metadata_json TEXT);
CREATE TABLE tags(resource_id INTEGER,tag TEXT); CREATE TABLE provenance(id INTEGER,resource_version_id INTEGER,source_resource_id INTEGER,source_ref TEXT,author TEXT,usage_count INTEGER,last_modified TEXT,metadata_json TEXT);
CREATE TABLE verifications(id INTEGER,resource_version_id INTEGER,actor_resource_id INTEGER,verified_at TEXT,verification_kind TEXT,metadata_json TEXT);
CREATE TABLE resource_aliases(id INTEGER,project_id INTEGER,resource_id INTEGER,alias_uri TEXT,reason TEXT); CREATE TABLE resource_access(resource_id INTEGER,tool TEXT,access_count INTEGER,first_access INTEGER,last_access INTEGER);
INSERT INTO schema_migrations VALUES(1,1),(2,2); PRAGMA user_version=2;
INSERT INTO resources(id,project_id,namespace,external_id,canonical_uri,kind,title,origin_kind,origin_id,authority,status,current_version_id) VALUES(1,'source','okf','observed','okf://source/observed','Service','Observed fixture','local-derived','okf-observe','derived','stable',11);
INSERT INTO resource_versions(id,resource_id,revision,source_format,body,raw_metadata,content_hash,indexed_at) VALUES(11,1,'1','markdown','# Observed fixture

## Details
Imported content.
','type: Service
title: Observed fixture
','hash',1);
INSERT INTO edges(id,src_resource_id,dst_ref,relation,confidence,source_resource_id,source_version_id) VALUES(2,1,'external:fixture','uses','extracted',1,11);`)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	source, err := tools.ReadKnowledgeSource(ctx, sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	if err = tools.ImportKnowledgeGit(ctx, source, tools.KnowledgeGitImport{SourceNamespace: "fixture", SourceProject: "source", DestinationProject: "demo", Checkout: main, Directory: "knowledge/import"}); err != nil {
		t.Fatal(err)
	}
	api := checkoutTestGateway(t)
	home, bundles := t.TempDir(), t.TempDir()
	if err = config.SaveClient(filepath.Join(home, ".amux/config.yaml"), config.Client{GatewayEndpoint: api.Endpoint(), APIKeyEnv: "AMUX_CODE_SYMBOL_TEST_KEY"}); err != nil {
		t.Fatal(err)
	}
	session, sessionCtx := connectCodeSymbolMCP(t, home, bundles, main, true)
	call := &sdk.CallToolParams{Name: "knowledge_get", Arguments: json.RawMessage(`{"resource":"Observed fixture"}`)}
	result, err := session.CallTool(sessionCtx, call)
	if err != nil {
		t.Fatal(err)
	}
	if got := codeSymbolText(t, result); result.IsError || !strings.Contains(got, "Imported content.") {
		t.Fatalf("read committed knowledge: error=%v, content=%q", result.IsError, got)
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
		repository.staged[path] = data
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
