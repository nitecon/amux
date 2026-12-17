package tools

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestImportedKnowledgeReadsCurrentAndTraversesOpaqueEdges(t *testing.T) {
	repo, git := newFixtureImportCheckout(t)
	path := knowledgeSourceFixture(t, 2, false)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`UPDATE resources SET external_id=CASE id WHEN 1 THEN 'original-id' ELSE 'inactive-id' END,title=CASE id WHEN 1 THEN 'Service title' ELSE 'Retired' END,kind='Service'; UPDATE resource_versions SET indexed_at=id; UPDATE edges SET relation='uses', confidence='high'; INSERT INTO resources(id,project_id,namespace,origin_kind,authority,canonical_uri,external_id,title,kind,status,current_version_id) VALUES(3,'project','actor','repository','repository','actor:target','target-id','Target','Person','stable',13); INSERT INTO resource_versions(id,resource_id,revision,source_format,body,content_hash,indexed_at) VALUES(13,3,'r1','text','actor body','target-hash',13); INSERT INTO edges(id,src_resource_id,dst_resource_id,relation,confidence,source_resource_id,source_version_id) VALUES(42,1,3,'checks','high',1,11)`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE resources SET origin_id='fixture'`); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	source, err := ReadKnowledgeSource(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	opts := KnowledgeGitImport{SourceNamespace: "legacy", SourceProject: "project", DestinationProject: "target", Checkout: repo, Directory: "knowledge/import"}
	preview, err := PreviewKnowledgeGit(source, opts)
	if err != nil || preview.Directory != "knowledge/import" {
		t.Fatalf("portable directory preview=%+v %v", preview, err)
	}
	if err := importKnowledgeGit(t.Context(), source, opts, git); err != nil {
		t.Fatal(err)
	}
	catalog, err := LoadImportedKnowledge(t.Context(), repo, opts.Directory, "target")
	if err != nil {
		t.Fatal(err)
	}
	if catalog.SourceProject != "project" || len(catalog.Resources) != 3 || catalog.Resources[1].CurrentVersion != nil || catalog.Resources[1].Status != "deleted" {
		t.Fatalf("catalog=%+v", catalog)
	}
	for _, query := range []string{"okf://project/path", "Service title", "original-id", "alias:opaque"} {
		got, err := catalog.Resolve(query)
		if err != nil || got == nil || got.URI != "okf://project/path" || string(got.Body) != "body" || !strings.Contains(string(got.Metadata), "9007199254740993") {
			t.Fatalf("resolve %q=%+v %v", query, got, err)
		}
	}
	if got, err := catalog.Resolve("urn:opaque"); err != nil || got == nil || got.CurrentVersion != nil {
		t.Fatalf("inactive lookup=%+v %v", got, err)
	}
	if card, err := catalog.Card(t.Context(), "urn:opaque"); err != nil || !strings.Contains(card, "# Retired") || strings.Contains(card, "actor body") {
		t.Fatalf("inactive card=%q err=%v", card, err)
	}
	if graph, err := catalog.Graph(t.Context(), "urn:opaque", GraphOptions{Depth: 1, Limit: 10}); err != nil || !strings.Contains(graph, "No matching relationships") {
		t.Fatalf("inactive graph=%q err=%v", graph, err)
	}
	graph, err := catalog.Graph(t.Context(), "okf://project/path", GraphOptions{Direction: "both", Depth: 1, Limit: 10})
	if err != nil || !strings.Contains(graph, "uses okf://project/path -> ?external:unresolved") {
		t.Fatalf("graph=%q %v", graph, err)
	}
	graph, err = catalog.Graph(t.Context(), "actor:target", GraphOptions{Direction: "in", Depth: 1, Limit: 10})
	if err != nil || !strings.Contains(graph, "checks okf://project/path -> actor:target") {
		t.Fatalf("incoming graph=%q %v", graph, err)
	}
	edgeTable := catalog.Resources[0].data.Tables["edges"]
	for i, col := range edgeTable.Columns {
		if col == "source_version_id" {
			edgeTable.Rows[0][i].Value = json.Number("12")
		}
	}
	if _, err := catalog.Graph(t.Context(), "okf://project/path", GraphOptions{Direction: "out", Depth: 1, Limit: 10}); err == nil {
		t.Fatal("accepted edge from a stale source version")
	}
	if _, err := LoadImportedKnowledge(t.Context(), repo, opts.Directory, "other-project"); err == nil {
		t.Fatal("accepted wrong destination project")
	}
	if err := os.WriteFile(filepath.Join(repo, opts.Directory, "resources/1/body.md"), []byte("tampered"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadImportedKnowledge(t.Context(), repo, opts.Directory, "target"); err == nil {
		t.Fatal("accepted body/metadata mismatch")
	}
}

func TestImportedKnowledgeRejectsIncompleteAndEscapingImports(t *testing.T) {
	root := t.TempDir()
	if _, err := LoadImportedKnowledge(t.Context(), root, "../elsewhere", "target"); err == nil {
		t.Fatal("accepted outside path")
	}
	if _, err := LoadImportedKnowledge(t.Context(), root, "nested/../../elsewhere", "target"); err == nil {
		t.Fatal("accepted portable slash path escaping checkout")
	}
	if err := os.Mkdir(filepath.Join(root, "import"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "import/manifest.json"), []byte(`{"source_namespace":"x","destination_project":"target","source_sha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","step":1,"total":2,"complete":false}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadImportedKnowledge(t.Context(), root, "import", "target"); err == nil {
		t.Fatal("accepted incomplete import")
	}
}

func TestImportedKnowledgeResolutionDoesNotGuessAcrossMatches(t *testing.T) {
	version := int64(1)
	catalog := ImportedKnowledge{Resources: []ImportedKnowledgeResource{
		{URI: "okf://one", Title: "Alpha", ExternalID: "a", Aliases: []string{"Alpha alias"}, CurrentVersion: &version},
		{URI: "okf://two", Title: "Alpha alias extension", ExternalID: "b", CurrentVersion: &version},
	}}
	for _, query := range []string{"Alpha", "Alpha alias"} {
		if item, err := catalog.Resolve(query); err == nil || item != nil {
			t.Fatalf("ambiguous %q returned %+v %v", query, item, err)
		}
	}
	item, err := catalog.Resolve("okf://one")
	if err != nil || item == nil || item.URI != "okf://one" {
		t.Fatalf("exact URI=%+v %v", item, err)
	}
}
