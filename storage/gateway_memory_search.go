package storage

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

const gatewayMemorySearchMigration = 53

type GatewayMemorySearchDocument struct {
	MemoryID          string
	ServerRevision    int64
	ProjectionVersion int
	ModelIdentity     string
	Dimension         int
	Vector            []byte
}

type GatewayMemorySearchSegment struct {
	Ordinal     int
	HeadingPath *string
	Searchable  string
}

type GatewayMemorySearchRow struct {
	Record   GatewayMemory
	Document *GatewayMemorySearchDocument
}

type GatewayMemoryLexicalHit struct {
	ID      string
	Score   float64
	Ordinal int
}

func migrateGatewayMemorySearch(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS gateway_memory_search_documents (
 memory_id TEXT PRIMARY KEY REFERENCES gateway_memories(id) ON DELETE CASCADE,
 server_revision INTEGER NOT NULL,
 projection_version INTEGER NOT NULL,
 model_identity TEXT NOT NULL,
 dimension INTEGER NOT NULL,
 vector BLOB
);
CREATE TABLE IF NOT EXISTS gateway_memory_search_segments (
 id INTEGER PRIMARY KEY,
 memory_id TEXT NOT NULL REFERENCES gateway_memories(id) ON DELETE CASCADE,
 segment_no INTEGER NOT NULL,
 heading_path TEXT,
 UNIQUE(memory_id,segment_no)
);
CREATE VIRTUAL TABLE IF NOT EXISTS gateway_memory_segments_fts USING fts5(searchable,tokenize='porter unicode61');
INSERT OR IGNORE INTO amux_go_migrations(version) VALUES(?)`, gatewayMemorySearchMigration)
	return err
}

// memorySearchScope is a caller-supplied list of authorized project identifiers.
func memorySearchScope(projects []string) (string, []any) {
	placeholders := make([]string, len(projects))
	args := make([]any, len(projects))
	for i, project := range projects {
		placeholders[i], args[i] = "?", project
	}
	return strings.Join(placeholders, ","), args
}

// SearchCorpus returns a page of live canonical records and optional derived
// documents in ID order. All calls in a transaction share its snapshot.
func (t *GatewayMemoryTx) SearchCorpus(ctx context.Context, projects []string, afterID string, limit int) ([]GatewayMemorySearchRow, error) {
	result := []GatewayMemorySearchRow{}
	if len(projects) == 0 || limit <= 0 {
		return result, nil
	}
	placeholders, args := memorySearchScope(projects)
	query := `SELECT m.*,d.memory_id,d.server_revision,d.projection_version,d.model_identity,d.dimension,d.vector
 FROM (` + gatewayMemorySelect + `) m LEFT JOIN gateway_memory_search_documents d ON d.memory_id=m.id
 WHERE m.project_ident IN (` + placeholders + `) AND m.tombstoned_at IS NULL AND m.id>?
 ORDER BY m.id LIMIT ?`
	args = append(args, afterID, limit)
	rows, err := t.tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		scanner := &memorySearchRowScanner{rows: rows}
		record, err := scanGatewayMemory(scanner)
		if err != nil {
			return nil, err
		}
		entry := GatewayMemorySearchRow{Record: record}
		if scanner.id.Valid {
			entry.Document = &GatewayMemorySearchDocument{MemoryID: scanner.id.String, ServerRevision: scanner.revision.Int64, ProjectionVersion: int(scanner.version.Int64), ModelIdentity: scanner.model.String, Dimension: int(scanner.dimension.Int64), Vector: scanner.vector}
		}
		result = append(result, entry)
	}
	return result, rows.Err()
}

type memorySearchRowScanner struct {
	rows                         *sql.Rows
	id, model                    sql.NullString
	revision, version, dimension sql.NullInt64
	vector                       []byte
}

func (s *memorySearchRowScanner) Scan(dest ...any) error {
	dest = append(dest, &s.id, &s.revision, &s.version, &s.model, &s.dimension, &s.vector)
	return s.rows.Scan(dest...)
}

// ReplaceMemorySearch atomically replaces a projection only if its canonical
// record still belongs to project, is live, and has the captured revision.
func (t *GatewayMemoryTx) ReplaceMemorySearch(ctx context.Context, project string, document GatewayMemorySearchDocument, segments []GatewayMemorySearchSegment) (bool, error) {
	var matches bool
	if err := t.tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_memories WHERE id=? AND project_ident=? AND server_revision=? AND tombstoned_at IS NULL)`, document.MemoryID, project, document.ServerRevision).Scan(&matches); err != nil || !matches {
		return false, err
	}
	if _, err := t.tx.ExecContext(ctx, `SAVEPOINT memory_search_replace`); err != nil {
		return false, err
	}
	completed := false
	defer func() {
		if !completed {
			_, _ = t.tx.ExecContext(ctx, `ROLLBACK TO memory_search_replace`)
			_, _ = t.tx.ExecContext(ctx, `RELEASE memory_search_replace`)
		}
	}()
	if err := t.InvalidateMemorySearch(ctx, document.MemoryID); err != nil {
		return false, err
	}
	if _, err := t.tx.ExecContext(ctx, `INSERT INTO gateway_memory_search_documents(memory_id,server_revision,projection_version,model_identity,dimension,vector) VALUES(?,?,?,?,?,?)`, document.MemoryID, document.ServerRevision, document.ProjectionVersion, document.ModelIdentity, document.Dimension, document.Vector); err != nil {
		return false, err
	}
	for _, segment := range segments {
		result, err := t.tx.ExecContext(ctx, `INSERT INTO gateway_memory_search_segments(memory_id,segment_no,heading_path) VALUES(?,?,?)`, document.MemoryID, segment.Ordinal, segment.HeadingPath)
		if err != nil {
			return false, err
		}
		id, err := result.LastInsertId()
		if err != nil {
			return false, err
		}
		if _, err := t.tx.ExecContext(ctx, `INSERT INTO gateway_memory_segments_fts(rowid,searchable) VALUES(?,?)`, id, segment.Searchable); err != nil {
			return false, err
		}
	}
	if _, err := t.tx.ExecContext(ctx, `RELEASE memory_search_replace`); err != nil {
		return false, err
	}
	completed = true
	return true, nil
}

// InvalidateMemorySearch removes the document and all associated FTS rows.
func (t *GatewayMemoryTx) InvalidateMemorySearch(ctx context.Context, id string) error {
	if _, err := t.tx.ExecContext(ctx, `DELETE FROM gateway_memory_segments_fts WHERE rowid IN (SELECT id FROM gateway_memory_search_segments WHERE memory_id=?)`, id); err != nil {
		return err
	}
	if _, err := t.tx.ExecContext(ctx, `DELETE FROM gateway_memory_search_segments WHERE memory_id=?`, id); err != nil {
		return err
	}
	_, err := t.tx.ExecContext(ctx, `DELETE FROM gateway_memory_search_documents WHERE memory_id=?`, id)
	return err
}

// SearchLexical returns raw BM25 segment hits within caller-authorized scopes.
// Invalid MATCH expressions and database errors are returned to the caller.
func (t *GatewayMemoryTx) SearchLexical(ctx context.Context, projects []string, query string, projectionVersion int, modelIdentity string, limit int) ([]GatewayMemoryLexicalHit, error) {
	result := []GatewayMemoryLexicalHit{}
	if len(projects) == 0 || limit <= 0 {
		return result, nil
	}
	placeholders, scope := memorySearchScope(projects)
	args := []any{query}
	args = append(args, scope...)
	args = append(args, projectionVersion, modelIdentity, limit)
	rows, err := t.tx.QueryContext(ctx, `SELECT m.id,bm25(gateway_memory_segments_fts),s.segment_no
 FROM gateway_memory_segments_fts
 JOIN gateway_memory_search_segments s ON s.id=gateway_memory_segments_fts.rowid
 JOIN gateway_memory_search_documents d ON d.memory_id=s.memory_id
 JOIN gateway_memories m ON m.id=d.memory_id
 WHERE gateway_memory_segments_fts MATCH ? AND m.project_ident IN (`+placeholders+`)
 AND m.tombstoned_at IS NULL AND d.server_revision=m.server_revision AND d.projection_version=? AND d.model_identity=?
 ORDER BY bm25(gateway_memory_segments_fts),m.id,s.segment_no LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var hit GatewayMemoryLexicalHit
		if err := rows.Scan(&hit.ID, &hit.Score, &hit.Ordinal); err != nil {
			return nil, fmt.Errorf("read memory lexical hit: %w", err)
		}
		result = append(result, hit)
	}
	return result, rows.Err()
}
