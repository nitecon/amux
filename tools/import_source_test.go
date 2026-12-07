package tools

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func knowledgeSourceFixture(t *testing.T, version int, wrongOwner bool) string {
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
	if _, err := db.Exec(fmt.Sprintf("PRAGMA user_version=%d", version)); err != nil {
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
	if wrongOwner {
		if _, err := db.Exec(`UPDATE resource_versions SET resource_id=2 WHERE id=11`); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestKnowledgeSourceRejectsTextThatJSONWouldReplace(t *testing.T) {
	path := knowledgeSourceFixture(t, 2, false)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, updateErr := db.Exec(`UPDATE resources SET description=CAST(x'FF' AS TEXT) WHERE id=1`)
	closeErr := db.Close()
	if updateErr != nil || closeErr != nil {
		t.Fatalf("fixture update=%v close=%v", updateErr, closeErr)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ReadKnowledgeSource(t.Context(), path); err == nil || !strings.Contains(err.Error(), "UTF-8") {
		t.Fatalf("lossy source text was accepted: %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("source changed: %v", err)
	}
}

func TestKnowledgeSourcePreservesRowsAndReferences(t *testing.T) {
	path := knowledgeSourceFixture(t, 2, false)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := ReadKnowledgeSource(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.SHA256) != 64 || len(snapshot.Tables) != 10 {
		t.Fatalf("snapshot=%+v", snapshot)
	}
	table := snapshot.Tables["resources"]
	cols := make(map[string]int)
	for i, name := range table.Columns {
		cols[name] = i
	}
	row := table.Rows[0]
	if row[cols["updated_at"]] != int64(9007199254740993) || row[cols["metadata_json"]] != nil || !bytes.Equal(row[cols["future_extra"]].([]byte), []byte{0, 255}) {
		t.Fatalf("resource data changed: %#v", row)
	}
	if table.Rows[1][cols["status"]] != "deleted" || table.Rows[1][cols["current_version_id"]] != nil {
		t.Fatal("deleted resource or null pointer changed")
	}
	if len(snapshot.Tables["resource_versions"].Rows) != 2 || len(snapshot.Tables["resource_access"].Rows) != 1 || len(snapshot.Tables["edges"].Rows) != 1 {
		t.Fatal("durable data missing")
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("source changed: %v", err)
	}
}

func TestKnowledgeSourceRejectsUnsupportedAndDanglingVersions(t *testing.T) {
	for _, tc := range []struct {
		version int
		wrong   bool
	}{{1, false}, {3, false}, {2, true}} {
		if _, err := ReadKnowledgeSource(context.Background(), knowledgeSourceFixture(t, tc.version, tc.wrong)); err == nil {
			t.Fatalf("accepted version=%d wrong-owner=%v", tc.version, tc.wrong)
		}
	}
	path := knowledgeSourceFixture(t, 2, false)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DELETE FROM schema_migrations WHERE version=2`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadKnowledgeSource(t.Context(), path); err == nil {
		t.Fatal("accepted v2 header with missing migration evidence")
	}
}
