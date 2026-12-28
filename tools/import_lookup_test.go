package tools

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nitecon/amux/storage"
)

func TestImportedKnowledgeReadsCurrentAndTraversesOpaqueEdges(t *testing.T) {
	repo, git := newFixtureImportCheckout(t)
	path := knowledgeSourceFixture(t)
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
	source, err := readImportedKnowledgeFixture(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	opts := importedKnowledgeFixtureOptions{SourceNamespace: "legacy", SourceProject: "project", DestinationProject: "target", Checkout: repo, Directory: "knowledge/import"}
	writeImportedKnowledgeFixture(t, source, opts, git)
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

func TestImportedKnowledgeReadsEmptyBlobBody(t *testing.T) {
	path := knowledgeSourceFixture(t)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE resources SET external_id='id-'||id,title='Title '||id,kind='Service',origin_id='fixture'; UPDATE resource_versions SET body=x'' WHERE id=11; UPDATE edges SET relation='uses',confidence='high'`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	source, err := readImportedKnowledgeFixture(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	versionTable := source.Tables["resource_versions"]
	bodyColumn := knowledgeColumn(versionTable, "body")
	if bodyColumn < 0 || len(versionTable.Rows) == 0 {
		t.Fatalf("source body column missing: %+v", versionTable.Columns)
	}
	if _, ok := versionTable.Rows[0][bodyColumn].([]byte); !ok {
		t.Fatalf("empty SQLite BLOB was not preserved as a BLOB: %#v", versionTable.Rows[0][bodyColumn])
	}
	repo, git := newFixtureImportCheckout(t)
	options := importedKnowledgeFixtureOptions{SourceNamespace: "agent-tools-fixture", SourceProject: "project", DestinationProject: "mapped-project", Checkout: repo, Directory: "knowledge/empty-blob"}
	writeImportedKnowledgeFixture(t, source, options, git)
	catalog, err := LoadImportedKnowledge(t.Context(), repo, options.Directory, options.DestinationProject)
	if err != nil {
		t.Fatal(err)
	}
	item, err := catalog.Resolve("okf://project/path")
	if err != nil || item == nil || len(item.Body) != 0 {
		t.Fatalf("empty BLOB resource=%+v err=%v", item, err)
	}
}

func TestImportedKnowledgeReadsObservations(t *testing.T) {
	repo, git := newFixtureImportCheckout(t)
	path := knowledgeSourceFixture(t)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
UPDATE resources SET external_id=CASE id WHEN 1 THEN 'base' ELSE 'actor' END,title=CASE id WHEN 1 THEN 'Base' ELSE 'Actor' END,kind='Thing';
UPDATE resource_versions SET indexed_at=id;
UPDATE edges SET relation='uses',confidence='high';
INSERT INTO resources(id,project_id,namespace,external_id,canonical_uri,kind,title,origin_kind,origin_id,authority,status,current_version_id,metadata_json) VALUES
(3,'project','okf','observations/unit.md','okf://project/okf-observe/observations/unit.md','Observation','Observed task','local-derived','okf-observe','derived','draft',14,'{"extractor":"okf-observe/1","work_id":"unit"}'),
(4,'project','okf','code/file.md','okf://project/okf-synth/code/file.md','CodeFile','Synthetic','local-derived','okf-synth','derived','stable',NULL,'{}'),
(5,'project','symbol','key','symbol://project/path#key','symbol/function','Excluded symbol','local-derived','repo://project/path','derived','stable',NULL,'{}');
INSERT INTO resource_versions(id,resource_id,revision,source_format,body,raw_metadata,content_hash,indexed_at) VALUES
(13,3,'old','okf/0.2','original observation','extractor: okf-observe/1','old-hash',13),
(14,3,'new','okf/0.2','durable observation','extractor: okf-observe/1','new-hash',14);
INSERT INTO edges(id,src_resource_id,dst_resource_id,relation,confidence,extractor,source_resource_id,source_version_id,content_hash,metadata_json) VALUES(43,3,5,'observed','high','okf/0.2',3,14,'edge-hash','{}');`)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	source, err := readImportedKnowledgeFixture(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	opts := importedKnowledgeFixtureOptions{SourceNamespace: "legacy", SourceProject: "project", DestinationProject: "target", Checkout: repo, Directory: "knowledge/observations"}
	writeImportedKnowledgeFixture(t, source, opts, git)
	for _, id := range []string{"4", "5"} {
		if _, err := os.Stat(filepath.Join(repo, opts.Directory, "resources", id)); !os.IsNotExist(err) {
			t.Fatalf("derived resource %s retained: %v", id, err)
		}
	}
	catalog, err := LoadImportedKnowledge(t.Context(), repo, opts.Directory, "target")
	if err != nil {
		t.Fatal(err)
	}
	item, err := catalog.Resolve("okf://project/okf-observe/observations/unit.md")
	if err != nil || item == nil || string(item.Body) != "durable observation" || !strings.Contains(string(item.Metadata), "okf-observe/1") {
		t.Fatalf("observation=%+v err=%v", item, err)
	}
	graph, err := catalog.Graph(t.Context(), item.URI, GraphOptions{Direction: "out", Depth: 1, Limit: 10})
	if err != nil || !strings.Contains(graph, "?symbol://project/path#key") {
		t.Fatalf("observation graph=%q err=%v", graph, err)
	}
}

type importedKnowledgeFixtureSource struct {
	SHA256 string
	Tables map[string]storage.SQLiteTable
}

type importedKnowledgeFixtureOptions struct {
	SourceNamespace, SourceProject, DestinationProject, Checkout, Directory string
}

func readImportedKnowledgeFixture(ctx context.Context, path string) (importedKnowledgeFixtureSource, error) {
	tables := []string{"resources", "resource_versions", "content_segments", "edges", "tags", "provenance", "verifications", "resource_aliases", "resource_access"}
	snapshot, err := storage.ReadSQLiteTables(ctx, path, tables)
	return importedKnowledgeFixtureSource{SHA256: snapshot.SHA256, Tables: snapshot.Tables}, err
}

func writeImportedKnowledgeFixture(t *testing.T, source importedKnowledgeFixtureSource, options importedKnowledgeFixtureOptions, repo *fixtureImportRepository) {
	t.Helper()
	files, err := importedKnowledgeFixtureFiles(source, options.SourceProject)
	if err != nil {
		t.Fatal(err)
	}
	marker := knowledgeGitMarker{
		SourceNamespace: options.SourceNamespace, SourceProject: options.SourceProject,
		DestinationProject: options.DestinationProject, SourceSHA256: source.SHA256,
		Excluded: map[string]int{}, Step: 1, Total: 1, Complete: true,
	}
	files["manifest.json"], err = json.Marshal(marker)
	if err != nil {
		t.Fatal(err)
	}
	files[".gitattributes"] = []byte("* -text\n")
	for name, data := range files {
		path := filepath.Join(options.Checkout, filepath.FromSlash(options.Directory), name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if repo == nil {
		importGitCommand(t, options.Checkout, "add", "--", options.Directory)
		importGitCommand(t, options.Checkout, "commit", "-qm", "Imported knowledge fixture")
		return
	}
	repo.index, err = importFixtureFiles(options.Checkout)
	if err != nil {
		t.Fatal(err)
	}
	repo.commitStaged()
}

func importGitCommand(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func importedKnowledgeFixtureCheckout(t *testing.T) string {
	t.Helper()
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "missing"))
	repo := t.TempDir()
	importGitCommand(t, repo, "init", "-q")
	importGitCommand(t, repo, "config", "user.name", "Fixture")
	importGitCommand(t, repo, "config", "user.email", "fixture@example.invalid")
	if err := os.WriteFile(filepath.Join(repo, "existing.txt"), []byte("preserve\n"), 0600); err != nil {
		t.Fatal(err)
	}
	importGitCommand(t, repo, "add", "existing.txt")
	importGitCommand(t, repo, "commit", "-qm", "initial")
	return repo
}

type fixtureImportRepository struct {
	committed []map[string]string
	index     map[string]string
}

func (repo *fixtureImportRepository) checkoutTools() CheckoutTools {
	head := repo.committed[len(repo.committed)-1]
	index := repo.index
	if index == nil {
		index = head
	}
	return CheckoutTools{Git: &checkoutFixtureGit{staged: index, head: head}}
}

func (repo *fixtureImportRepository) stageFiles(t *testing.T, checkout string, paths ...string) {
	t.Helper()
	if repo.index == nil {
		repo.index = maps.Clone(repo.committed[len(repo.committed)-1])
	}
	for _, path := range paths {
		contents, err := os.ReadFile(filepath.Join(checkout, filepath.FromSlash(path)))
		if err != nil {
			t.Fatal(err)
		}
		repo.index[path] = string(contents)
	}
}

func (repo *fixtureImportRepository) commitStaged() {
	repo.committed = append(repo.committed, repo.index)
	repo.index = nil
}

func importFixtureFiles(checkout string) (map[string]string, error) {
	files := make(map[string]string)
	err := fs.WalkDir(os.DirFS(checkout), ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		content, err := os.ReadFile(filepath.Join(checkout, filepath.FromSlash(path)))
		if err != nil {
			return err
		}
		files[path] = string(content)
		return nil
	})
	return files, err
}

func newFixtureImportCheckout(t *testing.T) (string, *fixtureImportRepository) {
	t.Helper()
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "existing.txt"), []byte("preserve\n"), 0600); err != nil {
		t.Fatal(err)
	}
	snapshot, err := importFixtureFiles(repo)
	if err != nil {
		t.Fatal(err)
	}
	return repo, &fixtureImportRepository{committed: []map[string]string{snapshot}}
}

func requireKnowledgeGitIntegration(t *testing.T) {
	t.Helper()
	if os.Getenv("AMUX_INTEGRATION") != "1" {
		t.Skip("requires native Git")
	}
}

func knowledgeSourceFixture(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "export.sqlite")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// Column names and affinities from agent-knowledge's pinned v2 schema;
	// one extra blob column checks that unknown data is retained unchanged.
	schema := `
CREATE TABLE schema_migrations(version INTEGER,applied_at INTEGER);
CREATE TABLE resources(id INTEGER,project_id TEXT,namespace TEXT,external_id TEXT,canonical_uri TEXT,kind TEXT,title TEXT,description TEXT,origin_kind TEXT,origin_id TEXT,authority TEXT,status TEXT,stale_after TEXT,current_version_id INTEGER,created_at INTEGER,updated_at INTEGER,metadata_json TEXT,future_extra BLOB);
CREATE TABLE resource_versions(id INTEGER,resource_id INTEGER,revision TEXT,source_format TEXT,media_type TEXT,body TEXT,raw_metadata TEXT,content_hash TEXT,generated_by TEXT,generated_at TEXT,indexed_at INTEGER);
CREATE TABLE content_segments(id INTEGER,resource_version_id INTEGER,ordinal INTEGER,title TEXT,heading_path TEXT,text TEXT,start_line INTEGER,end_line INTEGER,start_byte INTEGER,end_byte INTEGER,token_count INTEGER,content_hash TEXT,metadata_json TEXT);
CREATE TABLE edges(id INTEGER,src_resource_id INTEGER,dst_resource_id INTEGER,dst_ref TEXT,relation TEXT,confidence TEXT,extractor TEXT,source_resource_id INTEGER,source_version_id INTEGER,start_line INTEGER,end_line INTEGER,start_byte INTEGER,end_byte INTEGER,content_hash TEXT,metadata_json TEXT);
CREATE TABLE tags(resource_id INTEGER,tag TEXT);
CREATE TABLE provenance(id INTEGER,resource_version_id INTEGER,source_resource_id INTEGER,source_ref TEXT,author TEXT,usage_count INTEGER,last_modified TEXT,metadata_json TEXT);
CREATE TABLE verifications(id INTEGER,resource_version_id INTEGER,actor_resource_id INTEGER,verified_at TEXT,verification_kind TEXT,metadata_json TEXT);
CREATE TABLE resource_aliases(id INTEGER,project_id TEXT,resource_id INTEGER,alias_uri TEXT,reason TEXT);
CREATE TABLE resource_access(resource_id INTEGER,tool TEXT,access_count INTEGER,first_access INTEGER,last_access INTEGER);`
	if _, err := db.Exec(schema); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("PRAGMA user_version=2"); err != nil {
		t.Fatal(err)
	}
	statements := []string{
		`INSERT INTO schema_migrations VALUES(1,100),(2,200)`,
		`INSERT INTO resources(id,project_id,namespace,origin_kind,authority,canonical_uri,status,current_version_id,updated_at,metadata_json,future_extra) VALUES(1,'project','okf','repository','repository','okf://project/path','stable',11,9007199254740993,NULL,x'00FF'),(2,'project','actor','repository','repository','urn:opaque','deleted',NULL,7,'{}',NULL)`,
		`INSERT INTO resource_versions(id,resource_id,revision,source_format,body,content_hash) VALUES(11,1,'r1','markdown','body','arbitrary-source-hash'),(12,1,'r2','markdown',NULL,'old-hash')`,
		`INSERT INTO content_segments(id,resource_version_id,ordinal,text) VALUES(31,11,0,'segment')`,
		`INSERT INTO edges(id,src_resource_id,dst_resource_id,dst_ref,source_resource_id,source_version_id,metadata_json) VALUES(41,1,NULL,'external:unresolved',1,11,'{"x":1}')`,
		`INSERT INTO resource_aliases(id,project_id,resource_id,alias_uri,reason) VALUES(51,'project',1,'alias:opaque',NULL)`,
		`INSERT INTO tags(resource_id,tag) VALUES(1,'release')`,
		`INSERT INTO provenance(id,resource_version_id,source_resource_id,source_ref) VALUES(61,11,NULL,'unknown:source')`,
		`INSERT INTO verifications(id,resource_version_id,actor_resource_id,verification_kind) VALUES(71,11,2,'review')`,
		`INSERT INTO resource_access(resource_id,tool,access_count,first_access,last_access) VALUES(1,'get',9,1,2)`,
	}
	for _, query := range statements {
		if _, err := db.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func knowledgeRow(table storage.SQLiteTable, row []any) ([]knowledgeGitCell, error) {
	cells := make([]knowledgeGitCell, len(row))
	for i, value := range row {
		switch v := value.(type) {
		case nil:
			cells[i] = knowledgeGitCell{Type: "null"}
		case int64:
			cells[i] = knowledgeGitCell{Type: "integer", Value: v}
		case float64:
			cells[i] = knowledgeGitCell{Type: "real", Value: v}
		case string:
			cells[i] = knowledgeGitCell{Type: "text", Value: v}
		case []byte:
			cells[i] = knowledgeGitCell{Type: "blob", Value: hex.EncodeToString(v)}
		default:
			return nil, fmt.Errorf("unsupported SQLite value in %v", table.Columns)
		}
	}
	return cells, nil
}

func knowledgeColumn(table storage.SQLiteTable, name string) int {
	for i, col := range table.Columns {
		if col == name {
			return i
		}
	}
	return -1
}

func importedKnowledgeFixtureFiles(source importedKnowledgeFixtureSource, project string) (map[string][]byte, error) {
	resources, ok := source.Tables["resources"]
	if !ok {
		return nil, errors.New("knowledge source has no resources table")
	}
	versions, ok := source.Tables["resource_versions"]
	if !ok {
		return nil, errors.New("knowledge source has no versions table")
	}
	rid, projectCol := knowledgeColumn(resources, "id"), knowledgeColumn(resources, "project_id")
	namespaceCol, originCol, authorityCol, uriCol := knowledgeColumn(resources, "namespace"), knowledgeColumn(resources, "origin_kind"), knowledgeColumn(resources, "authority"), knowledgeColumn(resources, "canonical_uri")
	originIDCol := knowledgeColumn(resources, "origin_id")
	currentCol := knowledgeColumn(resources, "current_version_id")
	vid, owner, body := knowledgeColumn(versions, "id"), knowledgeColumn(versions, "resource_id"), knowledgeColumn(versions, "body")
	if rid < 0 || projectCol < 0 || namespaceCol < 0 || originCol < 0 || originIDCol < 0 || authorityCol < 0 || uriCol < 0 || currentCol < 0 || vid < 0 || owner < 0 || body < 0 {
		return nil, errors.New("knowledge source schema is incomplete")
	}
	selected := map[int64][]any{}
	resourceURIs := map[int64]string{}
	for _, row := range resources.Rows {
		id, ok := row[rid].(int64)
		uri, valid := row[uriCol].(string)
		if !ok || !valid {
			return nil, errors.New("invalid knowledge resource identity")
		}
		resourceURIs[id] = uri
		if row[projectCol] != project {
			continue
		}
		namespace, _ := row[namespaceCol].(string)
		origin, _ := row[originCol].(string)
		originID, _ := row[originIDCol].(string)
		authority, _ := row[authorityCol].(string)
		switch {
		case namespace == "file" && origin == "repository" && authority == "repository":

		case namespace == "symbol" && origin == "local-derived" && authority == "derived":

		case namespace == "external" && origin == "external" && authority == "derived":

		case namespace == "okf" && origin == "local-derived" && authority == "derived" && originID == "okf-observe":
			selected[id] = row
		case namespace == "okf" && origin == "local-derived" && authority == "derived" && originID == "okf-synth":

		case (namespace == "okf" || namespace == "docs" || namespace == "actor") && origin == "repository" && authority == "repository":
			selected[id] = row
		default:
			return nil, fmt.Errorf("unsupported knowledge namespace/origin/authority: %q/%q/%q (origin_id %q)", namespace, origin, authority, originID)
		}
	}
	byVersion := make(map[int64][]any)
	for _, row := range versions.Rows {
		version, ok := row[vid].(int64)
		if !ok {
			return nil, fmt.Errorf("invalid fixture version identity")
		}
		byVersion[version] = row
	}
	build := func(id int64, version *int64) (map[string][]byte, error) {
		data := knowledgeGitResource{ActiveVersion: version, Tables: map[string]knowledgeGitTable{}, References: map[string]string{}}
		for _, name := range []string{"resources", "resource_versions", "content_segments", "edges", "tags", "provenance", "verifications", "resource_aliases", "resource_access"} {
			table, ok := source.Tables[name]
			if !ok {
				return nil, fmt.Errorf("knowledge source lacks %s", name)
			}
			out := knowledgeGitTable{Columns: table.Columns, Rows: [][]knowledgeGitCell{}}
			column := "resource_id"
			switch name {
			case "resources", "resource_versions":
				column = "id"
			case "content_segments", "provenance", "verifications":
				column = "resource_version_id"
			case "edges":
				column = "source_version_id"
			}
			idx := knowledgeColumn(table, column)
			if idx < 0 {
				return nil, fmt.Errorf("knowledge source lacks %s.%s", name, column)
			}
			for _, row := range table.Rows {
				match := false
				switch name {
				case "resources":
					match = row[idx] == id
				case "resource_versions", "content_segments", "provenance", "verifications", "edges":
					match = version != nil && row[idx] == *version
				default:
					match = row[idx] == id
				}
				if match {
					if name == "edges" {
						for _, col := range []string{"src_resource_id", "dst_resource_id", "source_resource_id"} {
							ref, ok := row[knowledgeColumn(table, col)].(int64)
							if ok {
								if _, kept := selected[ref]; !kept {
									uri, found := resourceURIs[ref]
									if !found {
										return nil, errors.New("edge references missing resource")
									}
									data.References[fmt.Sprint(ref)] = uri
								}
							}
						}
					}
					cells, err := knowledgeRow(table, row)
					if err != nil {
						return nil, err
					}
					out.Rows = append(out.Rows, cells)
				}
			}
			data.Tables[name] = out
		}
		meta, err := json.Marshal(data)
		if err != nil {
			return nil, err
		}
		base := filepath.Join("resources", fmt.Sprint(id))
		out := map[string][]byte{filepath.Join(base, "current.json"): meta, filepath.Join(base, "body.md"): nil}
		if version != nil {
			row, found := byVersion[*version]
			if !found || row[owner] != id {
				return nil, errors.New("knowledge current version belongs to another resource")
			}
			switch value := row[body].(type) {
			case nil:
			case string:
				out[filepath.Join(base, "body.md")] = []byte(value)
			case []byte:
				out[filepath.Join(base, "body.md")] = append([]byte{}, value...)
			default:
				return nil, errors.New("unsupported knowledge body value")
			}
		}
		return out, nil
	}
	files := make(map[string][]byte)
	for id, row := range selected {
		var version *int64
		if raw := row[currentCol]; raw != nil {
			current, ok := raw.(int64)
			if !ok {
				return nil, fmt.Errorf("invalid current fixture version")
			}
			version = &current
		}
		output, err := build(id, version)
		if err != nil {
			return nil, err
		}
		for path, data := range output {
			if data != nil {
				files[path] = data
			}
		}
	}
	return files, nil
}
