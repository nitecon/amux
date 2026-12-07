package memory

import (
	"crypto/sha256"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func legacySourceFixture(t *testing.T) (string, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "legacy.sqlite")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, statement := range []string{
		`CREATE TABLE schema_version(version INTEGER)`,
		`INSERT INTO schema_version VALUES(13)`,
		`CREATE TABLE memories(id TEXT PRIMARY KEY,content TEXT,project TEXT,tags TEXT,access_count INTEGER,embedding BLOB,unknown_source TEXT)`,
		`CREATE TABLE memory_concepts(memory_id TEXT PRIMARY KEY,current_revision INTEGER,raw_frontmatter TEXT)`,
		`CREATE TABLE memory_revisions(id TEXT,memory_id TEXT,revision INTEGER,snapshot_json TEXT,content_hash TEXT,operation TEXT,actor TEXT)`,
		`CREATE TABLE project_working_context(content TEXT)`,
		`INSERT INTO project_working_context VALUES('retired shared context')`,
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	for _, table := range legacyMemoryTables[4:] {
		if _, err := db.Exec(`CREATE TABLE "` + table + `"(retained_metadata TEXT)`); err != nil {
			t.Fatal(err)
		}
	}
	id := "a36b4afa-be55-4436-8449-a9bb94df2372"
	if _, err := db.Exec(`INSERT INTO memories VALUES(?,?,?,?,?,?,?)`, id, "Fixture beta", GlobalScopeIdent, nil, int64(9007199254740993), []byte{1, 2, 3}, `{"large":9007199254740993}`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO memory_revisions VALUES(?,?,?,?,?,?,?)`, "revision-id", id, int64(1), pinnedLegacySnapshot, pinnedLegacyHash, "create", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO memory_concepts VALUES(?,?,?)`, id, int64(1), ""); err != nil {
		t.Fatal(err)
	}
	return path, id
}

func TestReadLegacyMemoryRetainsCurrentAndHistoricalSource(t *testing.T) {
	path, id := legacySourceFixture(t)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ReadLegacyMemory(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Memories) != 1 || len(got.Revisions) != 1 || got.Memories[id].CurrentRevision != 1 || got.Memories[id].Snapshot == nil {
		t.Fatalf("source identity/revisions=%+v", got)
	}
	current := got.Memories[id]
	if current.Fields["tags"] != nil || current.Fields["access_count"] != int64(9007199254740993) || current.Fields["unknown_source"] != `{"large":9007199254740993}` || string(current.Snapshot.Raw) != pinnedLegacySnapshot {
		t.Fatalf("lossy source fields: %+v", current)
	}
	if _, exists := current.Fields["embedding"]; exists {
		t.Fatal("derived embedding retained for import")
	}
	if _, exists := got.Metadata["project_working_context"]; exists {
		t.Fatal("retired shared working context retained")
	}
	if got.Revisions[0].Fields["actor"] != nil || string(got.Revisions[0].Snapshot.Raw) != pinnedLegacySnapshot {
		t.Fatal("revision metadata or exact snapshot changed")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) || got.SHA256 != fmt.Sprintf("%x", sha256.Sum256(before)) {
		t.Fatal("source database changed or fingerprint incorrect")
	}
}

func TestReadLegacyMemoryRejectsCorruptRevisionAndMissingCurrent(t *testing.T) {
	for _, tc := range []struct{ name, query, want string }{
		{"hash", `UPDATE memory_revisions SET snapshot_json='{}'`, "hash mismatch"},
		{"current", `UPDATE memory_concepts SET current_revision=2`, "no matching current revision"},
		{"version", `UPDATE schema_version SET version=14`, "unsupported"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, _ := legacySourceFixture(t)
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			_, err = db.Exec(tc.query)
			db.Close()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := ReadLegacyMemory(t.Context(), path); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("source validation error=%v", err)
			}
		})
	}
}
