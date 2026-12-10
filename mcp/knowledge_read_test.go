package mcp

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/tools"
)

func TestNativeKnowledgeReadSelectedCheckouts(t *testing.T) {
	ctx := t.Context()
	main, task := symbolMCPWorktrees(t)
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
	write := func(dir, title, body string) {
		t.Helper()
		p := filepath.Join(dir, ".agents", "knowledge")
		if err := os.MkdirAll(p, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, "a.md"), []byte("---\ntype: Service\ntitle: "+title+"\n---\n# "+title+"\n\n## Details\n"+body+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(main, "Primary fixture", "Primary body.")
	write(task, "Task fixture", "Task body.")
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
	host := httptest.NewServer(handler)
	defer host.Close()
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	home, bundles := t.TempDir(), t.TempDir()
	if err = config.SaveClient(filepath.Join(home, ".amux/config.yaml"), config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_CODE_SYMBOL_TEST_KEY"}); err != nil {
		t.Fatal(err)
	}
	a, ca := connectCodeSymbolMCP(t, home, bundles, main, true)
	defer a.Close()
	b, cb := connectCodeSymbolMCP(t, home, bundles, task, true)
	defer b.Close()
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
	write(task, "Changed task", "Changed body.")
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
