package memory

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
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

func TestReadLegacyMemoryRetainsCurrentSource(t *testing.T) {
	path, id := legacySourceFixture(t)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ReadLegacyMemory(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Memories) != 1 || got.Memories[id].CurrentRevision != 1 || got.Memories[id].Snapshot == nil {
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
	if _, exists := got.Metadata["memory_revisions"]; exists {
		t.Fatal("revision history retained")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) || got.SHA256 != fmt.Sprintf("%x", sha256.Sum256(before)) {
		t.Fatal("source database changed or fingerprint incorrect")
	}
}

func TestReadLegacyMemoryIgnoresMalformedNoncurrentRevisions(t *testing.T) {
	for _, tc := range []struct {
		name                string
		current, historical int64
	}{{"lower historical", 10, 1}, {"higher noncurrent", 1, 2}} {
		t.Run(tc.name, func(t *testing.T) {
			path, id := legacySourceFixture(t)
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(`UPDATE memory_revisions SET revision=?`, tc.current); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(`UPDATE memory_concepts SET current_revision=?`, tc.current); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(`INSERT INTO memory_revisions VALUES(?,?,?,?,?,?,?)`, "historical", id, tc.historical, `{"body":"incomplete"}`, "incorrect", "update", nil); err != nil {
				t.Fatal(err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			source, err := ReadLegacyMemory(t.Context(), path)
			if err != nil || source.Memories[id].CurrentRevision != tc.current || string(source.Memories[id].Snapshot.Raw) != pinnedLegacySnapshot {
				t.Fatalf("current source after invalid history: err=%v", err)
			}
		})
	}
}

func TestReadLegacyMemoryRejectsIncompleteCurrentEvenWithValidHash(t *testing.T) {
	path, _ := legacySourceFixture(t)
	raw := strings.Replace(pinnedLegacySnapshot, `,"sources":[]`, "", 1)
	sum := sha256.Sum256([]byte(raw))
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE memory_revisions SET snapshot_json=?,content_hash=?`, raw, fmt.Sprintf("%x", sum)); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadLegacyMemory(t.Context(), path); err == nil || !strings.Contains(err.Error(), `missing legacy snapshot field "sources"`) {
		t.Fatalf("incomplete current snapshot error=%v", err)
	}
}

func TestReadLegacyMemoryRejectsCurrentSnapshotWrongIdentity(t *testing.T) {
	path, id := legacySourceFixture(t)
	raw := strings.Replace(pinnedLegacySnapshot, id, "b36b4afa-be55-4436-8449-a9bb94df2372", 1)
	sum := sha256.Sum256([]byte(raw))
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE memory_revisions SET snapshot_json=?,content_hash=?`, raw, fmt.Sprintf("%x", sum)); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadLegacyMemory(t.Context(), path); err == nil || !strings.Contains(err.Error(), "snapshot identity does not match") {
		t.Fatalf("wrong current identity error=%v", err)
	}
}

func sparseCurrentSourceFixture(t *testing.T) (string, string, string) {
	t.Helper()
	path, id := legacySourceFixture(t)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`ALTER TABLE memories ADD COLUMN condenser_version TEXT`,
		`ALTER TABLE memories ADD COLUMN content_raw TEXT`,
		`ALTER TABLE memories ADD COLUMN agent TEXT`,
		`ALTER TABLE memories ADD COLUMN source_file TEXT`,
		`ALTER TABLE memories ADD COLUMN memory_type TEXT`,
		`ALTER TABLE memories ADD COLUMN superseded_by TEXT`,
		`UPDATE memories SET memory_type='user'`,
		`ALTER TABLE memory_concepts ADD COLUMN concept_type TEXT`,
		`ALTER TABLE memory_concepts ADD COLUMN title TEXT`,
		`ALTER TABLE memory_concepts ADD COLUMN description TEXT`,
		`ALTER TABLE memory_concepts ADD COLUMN resource TEXT`,
		`ALTER TABLE memory_concepts ADD COLUMN status TEXT`,
		`ALTER TABLE memory_concepts ADD COLUMN stale_after TEXT`,
		`ALTER TABLE memory_concepts ADD COLUMN generated_by TEXT`,
		`ALTER TABLE memory_concepts ADD COLUMN generated_at TEXT`,
		`ALTER TABLE memory_concepts ADD COLUMN extensions_json TEXT`,
		`UPDATE memory_concepts SET concept_type='Agent Memory/user',status='stable',extensions_json='{"x-agent-memory-derived":{"by":"agent-memory/enrich@1","fields":["title"]}}'`,
		`DROP TABLE memory_sources`,
		`CREATE TABLE memory_sources(memory_id TEXT,source_key TEXT)`,
		`DROP TABLE memory_verifications`,
		`CREATE TABLE memory_verifications(memory_id TEXT,actor TEXT)`,
		`DROP TABLE memory_relationships`,
		`CREATE TABLE memory_relationships(src_memory_id TEXT,dst_memory_id TEXT)`,
	} {
		if _, err := db.Exec(statement); err != nil {
			db.Close()
			t.Fatal(err)
		}
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal([]byte(pinnedLegacySnapshot), &top); err != nil {
		db.Close()
		t.Fatal(err)
	}
	var okf map[string]json.RawMessage
	if err := json.Unmarshal(top["okf"], &okf); err != nil {
		db.Close()
		t.Fatal(err)
	}
	for _, key := range []string{"title", "description", "resource", "stale_after", "generated_by", "generated_at", "extensions"} {
		delete(okf, key)
	}
	top["okf"], err = json.Marshal(okf)
	if err != nil {
		db.Close()
		t.Fatal(err)
	}
	for _, key := range []string{"condenser_version", "sources", "verifications", "relationships"} {
		delete(top, key)
	}
	rawBytes, err := json.Marshal(top)
	if err != nil {
		db.Close()
		t.Fatal(err)
	}
	raw := string(rawBytes)
	sum := sha256.Sum256([]byte(raw))
	if _, err := db.Exec(`UPDATE memory_revisions SET snapshot_json=?,content_hash=?`, raw, fmt.Sprintf("%x", sum)); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	return path, id, raw
}

func TestReadLegacyMemoryConvertsOnlyRelationallyProvenSparseCurrentSnapshot(t *testing.T) {
	path, id, original := sparseCurrentSourceFixture(t)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	source, err := ReadLegacyMemory(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := source.Memories[id].Snapshot
	if snapshot == nil || len(snapshot.OriginalRaw) == 0 || string(snapshot.OriginalRaw) != original {
		t.Fatalf("original sparse snapshot was not retained: %+v", snapshot)
	}
	originalHash := sha256.Sum256([]byte(original))
	if snapshot.OriginalHash != fmt.Sprintf("%x", originalHash) {
		t.Fatalf("original hash=%q", snapshot.OriginalHash)
	}
	effectiveHash := sha256.Sum256(snapshot.Raw)
	if snapshot.OriginalHash == fmt.Sprintf("%x", effectiveHash) {
		t.Fatal("conversion did not distinguish the original snapshot hash")
	}
	var effective map[string]json.RawMessage
	if err := json.Unmarshal(snapshot.Raw, &effective); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{"condenser_version": "null", "sources": "[]", "verifications": "[]", "relationships": "[]"} {
		if string(effective[key]) != want {
			t.Fatalf("effective %s=%s, want %s", key, effective[key], want)
		}
	}
	var effectiveOKF map[string]json.RawMessage
	if err := json.Unmarshal(effective["okf"], &effectiveOKF); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{"title": "null", "description": "null", "resource": "null", "stale_after": "null", "generated_by": "null", "generated_at": "null", "extensions": `{"x-agent-memory-derived":{"by":"agent-memory/enrich@1","fields":["title"]}}`} {
		if string(effectiveOKF[key]) != want {
			t.Fatalf("effective OKF %s=%s, want %s", key, effectiveOKF[key], want)
		}
	}
	if _, err := ParseLegacySnapshot(snapshot.Raw, fmt.Sprintf("%x", effectiveHash)); err != nil {
		t.Fatalf("effective snapshot is not importable: %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || string(before) != string(after) {
		t.Fatal("conversion modified the source database")
	}
}

func TestReadLegacyMemorySparseConversionRequiresEmptyCurrentRelations(t *testing.T) {
	for _, relation := range []struct{ table, key string }{
		{"memory_sources", "memory_id"},
		{"memory_verifications", "memory_id"},
		{"memory_relationships", "src_memory_id"},
	} {
		t.Run(relation.table, func(t *testing.T) {
			path, id, _ := sparseCurrentSourceFixture(t)
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			statement := `INSERT INTO "` + relation.table + `"("` + relation.key + `") VALUES(?)`
			if _, err := db.Exec(statement, id); err != nil {
				db.Close()
				t.Fatal(err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err := ReadLegacyMemory(t.Context(), path); err == nil || !strings.Contains(err.Error(), "current "+relation.table+" rows") {
				t.Fatalf("nonempty relation conversion error=%v", err)
			}
		})
	}
}

func TestReadLegacyMemorySparseConversionChecksPresentCurrentValues(t *testing.T) {
	for _, tc := range []struct{ name, update, want string }{
		{"body", `UPDATE memories SET content='different'`, "snapshot body differs"},
		{"status", `UPDATE memory_concepts SET status='deprecated'`, "snapshot OKF status differs"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, _, _ := sparseCurrentSourceFixture(t)
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(tc.update); err != nil {
				db.Close()
				t.Fatal(err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err := ReadLegacyMemory(t.Context(), path); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("snapshot/source mismatch error=%v", err)
			}
		})
	}
}

func TestReadLegacyMemorySparseConversionRejectsUnknownMissingFields(t *testing.T) {
	path, _, _ := sparseCurrentSourceFixture(t)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	var raw string
	if err := db.QueryRow(`SELECT snapshot_json FROM memory_revisions LIMIT 1`).Scan(&raw); err != nil {
		db.Close()
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &fields); err != nil {
		db.Close()
		t.Fatal(err)
	}
	delete(fields, "agent")
	encoded, err := json.Marshal(fields)
	if err != nil {
		db.Close()
		t.Fatal(err)
	}
	raw = string(encoded)
	sum := sha256.Sum256([]byte(raw))
	if _, err := db.Exec(`UPDATE memory_revisions SET snapshot_json=?,content_hash=?`, raw, fmt.Sprintf("%x", sum)); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadLegacyMemory(t.Context(), path); err == nil || !strings.Contains(err.Error(), `missing legacy snapshot field "agent"`) {
		t.Fatalf("unknown missing field error=%v", err)
	}
}

func TestSparseCurrentConversionRejectsInvalidUTF8EvenWhenHashMatches(t *testing.T) {
	raw := []byte{'{', '"', 'x', '"', ':', '"', 0xff, '"', '}'}
	sum := sha256.Sum256(raw)
	_, err := convertSparseCurrentSnapshot("a36b4afa-be55-4436-8449-a9bb94df2372", raw, fmt.Sprintf("%x", sum), nil, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "invalid legacy snapshot JSON") {
		t.Fatalf("invalid UTF-8 conversion error=%v", err)
	}
}

func TestReadLegacyMemoryRejectsCorruptRevisionAndMissingCurrent(t *testing.T) {
	for _, tc := range []struct{ name, query, want string }{
		{"hash", `UPDATE memory_revisions SET snapshot_json='{}'`, "hash mismatch"},
		{"duplicate", `INSERT INTO memory_revisions SELECT 'duplicate',memory_id,revision,snapshot_json,content_hash,operation,actor FROM memory_revisions`, "duplicate legacy revision"},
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
