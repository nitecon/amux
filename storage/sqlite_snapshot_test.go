package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestReadSQLiteTablesPreservesPinnedMemoryValuesAndDoesNotWriteSource(t *testing.T) {
	path := legacyMemoryFixture(t)
	before := legacyMemoryFileHash(t, path)

	snapshot, err := ReadSQLiteTables(t.Context(), path, []string{"memories", "memory_revisions"})
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.SHA256 != before {
		t.Fatalf("snapshot hash=%s, want source hash %s", snapshot.SHA256, before)
	}
	if got := legacyMemoryFileHash(t, path); got != before {
		t.Fatalf("read changed source hash: before=%s after=%s", before, got)
	}
	if _, included := snapshot.Tables["project_working_context"]; included {
		t.Fatal("reader included a table not explicitly selected")
	}

	memories := snapshot.Tables["memories"]
	wantColumns := []string{"id", "content", "tags", "project", "agent", "source_file", "created_at", "updated_at", "access_count", "embedding", "memory_type", "content_raw", "superseded_by", "condenser_version", "embedding_model"}
	if !reflect.DeepEqual(memories.Columns, wantColumns) {
		t.Fatalf("memory columns=%v, want %v", memories.Columns, wantColumns)
	}
	if len(memories.Rows) != 1 || len(memories.Rows[0]) != len(wantColumns) {
		t.Fatalf("memory rows=%#v", memories.Rows)
	}
	row := memories.Rows[0]
	if row[0] != "memory-id" || row[1] != "body" || row[3] != nil || row[4] != "" {
		t.Fatalf("text/null values changed: %#v", row[:5])
	}
	if value, ok := row[8].(int64); !ok || value != 9007199254740993 {
		t.Fatalf("large access count=%#v (%T)", row[8], row[8])
	}
	if value, ok := row[9].([]byte); !ok || !reflect.DeepEqual(value, []byte{0x00, 0x80, 0xff, 0x01}) {
		t.Fatalf("embedding blob=%#v (%T)", row[9], row[9])
	}
	if row[11] != "" || row[12] != nil {
		t.Fatalf("empty text and SQL NULL collapsed: content_raw=%#v superseded_by=%#v", row[11], row[12])
	}

	revisions := snapshot.Tables["memory_revisions"]
	if len(revisions.Rows) != 1 {
		t.Fatalf("revision rows=%#v", revisions.Rows)
	}
	if got, ok := revisions.Rows[0][6].(string); !ok || got != `{"body":"x","large":9007199254740993}` {
		t.Fatalf("snapshot JSON=%#v (%T)", revisions.Rows[0][6], revisions.Rows[0][6])
	}
}

func TestReadSQLiteTablesRejectsNonemptyWAL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA journal_mode=WAL; CREATE TABLE memories(id TEXT); INSERT INTO memories VALUES('committed');`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`BEGIN; INSERT INTO memories VALUES('pending');`); err != nil {
		t.Fatal(err)
	}
	walInfo, err := os.Stat(path + "-wal")
	if err != nil || walInfo.Size() == 0 {
		db.Close()
		t.Fatalf("fixture WAL is not non-empty: info=%v err=%v", walInfo, err)
	}
	_, readErr := ReadSQLiteTables(t.Context(), path, []string{"memories"})
	if readErr == nil || !strings.Contains(readErr.Error(), "non-empty WAL") || !strings.Contains(readErr.Error(), "standalone export") {
		db.Close()
		t.Fatalf("read error=%v, want actionable WAL rejection", readErr)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestReadSQLiteTablesRejectsInvalidRequestsAndMissingTables(t *testing.T) {
	path := legacyMemoryFixture(t)
	if _, err := ReadSQLiteTables(t.Context(), path, nil); err == nil {
		t.Fatal("accepted empty table selection")
	}
	for _, name := range []string{"memories; DROP TABLE memories", "sqlite_master", "missing_table"} {
		_, err := ReadSQLiteTables(t.Context(), path, []string{name})
		if err == nil {
			t.Errorf("accepted table request %q", name)
		}
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := ReadSQLiteTables(canceled, path, []string{"memories"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled read error=%v", err)
	}
}

func legacyMemoryFixture(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "legacy-v13.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	const schema = `
CREATE TABLE schema_version(version INTEGER PRIMARY KEY);
INSERT INTO schema_version(version) VALUES(13);
CREATE TABLE memories(
 id TEXT PRIMARY KEY, content TEXT NOT NULL, tags TEXT, project TEXT, agent TEXT,
 source_file TEXT, created_at TEXT NOT NULL, updated_at TEXT NOT NULL,
 access_count INTEGER DEFAULT 0, embedding BLOB, memory_type TEXT,
 content_raw TEXT, superseded_by TEXT, condenser_version TEXT, embedding_model TEXT
);
CREATE TABLE memory_concepts(
 memory_id TEXT PRIMARY KEY NOT NULL, concept_type TEXT NOT NULL, title TEXT,
 description TEXT, resource TEXT, status TEXT NOT NULL, stale_after TEXT,
 generated_by TEXT, generated_at TEXT, extensions_json TEXT NOT NULL,
 raw_frontmatter TEXT, current_revision INTEGER NOT NULL, virtual_path TEXT NOT NULL,
 created_at TEXT NOT NULL, updated_at TEXT NOT NULL
);
CREATE TABLE memory_revisions(
 id TEXT PRIMARY KEY NOT NULL, memory_id TEXT NOT NULL, revision INTEGER NOT NULL,
 parent_revision INTEGER, operation TEXT NOT NULL, actor TEXT, snapshot_json TEXT NOT NULL,
 content_hash TEXT NOT NULL, created_at TEXT NOT NULL
);
CREATE TABLE memory_sources(
 memory_id TEXT NOT NULL, source_key TEXT NOT NULL, ordinal INTEGER NOT NULL,
 resource TEXT NOT NULL, title TEXT, author TEXT, usage_count INTEGER,
 usage_window_from TEXT, usage_window_to TEXT, last_modified TEXT,
 metadata_json TEXT NOT NULL, PRIMARY KEY(memory_id,source_key)
);
CREATE TABLE memory_verifications(
 id TEXT PRIMARY KEY NOT NULL, memory_id TEXT NOT NULL, actor TEXT NOT NULL,
 verified_at TEXT NOT NULL, verification_kind TEXT, metadata_json TEXT NOT NULL
);
CREATE TABLE memory_relationships(
 id TEXT PRIMARY KEY NOT NULL, src_memory_id TEXT NOT NULL, dst_memory_id TEXT,
 dst_ref TEXT NOT NULL, relation TEXT NOT NULL, confidence TEXT NOT NULL,
 producer TEXT NOT NULL, source_revision INTEGER NOT NULL, ordinal INTEGER,
 metadata_json TEXT NOT NULL, created_at TEXT NOT NULL
);
CREATE TABLE memory_concept_tombstones(
 id TEXT PRIMARY KEY NOT NULL, memory_id TEXT NOT NULL, virtual_path TEXT NOT NULL,
 project TEXT, scope TEXT NOT NULL, last_revision INTEGER NOT NULL,
 content_hash TEXT NOT NULL, actor TEXT, reason TEXT, deleted_at TEXT NOT NULL
);
CREATE TABLE project_working_context(project TEXT PRIMARY KEY, content TEXT NOT NULL, version INTEGER NOT NULL, updated_at TEXT NOT NULL);
INSERT INTO memories VALUES(
 'memory-id','body','["tag"]',NULL,'','source', '2025-01-01T00:00:00Z',
 '2025-01-02T00:00:00Z',9007199254740993,x'0080ff01','user','',NULL,NULL,NULL
);
INSERT INTO memory_revisions VALUES(
 'revision-id','memory-id',1,NULL,'put',NULL,
 '{"body":"x","large":9007199254740993}',
 '0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef',
 '2025-01-02T00:00:00Z'
);`
	if _, err := db.Exec(schema); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func legacyMemoryFileHash(t *testing.T, path string) string {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256(content)
	return hex.EncodeToString(hash[:])
}
