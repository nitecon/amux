package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
)

const gatewayMemoryMigration = 45

type GatewayMemory struct {
	ID                  string          `json:"gateway_memory_id"`
	ProjectIdent        string          `json:"project_ident"`
	ServerRevision      int64           `json:"server_revision"`
	Content             string          `json:"content"`
	MemoryType          string          `json:"memory_type"`
	Tags                []string        `json:"tags"`
	ContentHash         string          `json:"content_hash"`
	ConceptHash         *string         `json:"concept_hash,omitempty"`
	OKF                 json.RawMessage `json:"okf,omitempty"`
	SourceAgentID       *string         `json:"source_agent_id"`
	SourceHostname      *string         `json:"source_hostname"`
	SourceClient        *string         `json:"source_client"`
	SourceClientVersion *string         `json:"source_client_version"`
	Provenance          any             `json:"provenance"`
	ClientCreatedAt     *int64          `json:"client_created_at"`
	ClientUpdatedAt     *int64          `json:"client_updated_at"`
	CreatedAt           int64           `json:"created_at"`
	UpdatedAt           int64           `json:"updated_at"`
	TombstonedAt        *int64          `json:"tombstoned_at"`
	Tombstone           bool            `json:"tombstone"`
}

// UnmarshalJSON keeps provenance as JSON so gateway clients can return
// arbitrary metadata without rounding its numbers during later writes.
func (item *GatewayMemory) UnmarshalJSON(data []byte) error {
	type wire GatewayMemory
	var value wire
	decoded := struct {
		*wire
		Provenance json.RawMessage `json:"provenance"`
	}{wire: &value}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	if decoded.Provenance != nil {
		value.Provenance = decoded.Provenance
	}
	*item = GatewayMemory(value)
	return nil
}

func migrateGatewayMemories(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS gateway_memories (
		id TEXT PRIMARY KEY,
		project_ident TEXT NOT NULL REFERENCES projects(ident) ON DELETE CASCADE,
		server_revision INTEGER NOT NULL,
		content TEXT NOT NULL,
		memory_type TEXT NOT NULL,
		tags TEXT NOT NULL DEFAULT '[]',
		content_hash TEXT NOT NULL,
		source_agent_id TEXT,
		source_hostname TEXT,
		source_client TEXT,
		source_client_version TEXT,
		provenance_json TEXT,
		client_created_at INTEGER,
		client_updated_at INTEGER,
		created_at INTEGER NOT NULL,
		updated_at INTEGER NOT NULL,
		tombstoned_at INTEGER,
		UNIQUE(project_ident,server_revision)
	);
	CREATE INDEX IF NOT EXISTS idx_gateway_memories_project_revision ON gateway_memories(project_ident,server_revision);
	CREATE INDEX IF NOT EXISTS idx_gateway_memories_project_updated ON gateway_memories(project_ident,updated_at DESC);
	CREATE INDEX IF NOT EXISTS idx_gateway_memories_project_hash ON gateway_memories(project_ident,content_hash);
		CREATE INDEX IF NOT EXISTS idx_gateway_memories_project_type ON gateway_memories(project_ident,memory_type);
		CREATE TABLE IF NOT EXISTS gateway_memory_client_links (
			project_ident TEXT NOT NULL REFERENCES projects(ident) ON DELETE CASCADE,
			client_id TEXT NOT NULL,
			local_memory_id TEXT NOT NULL,
			gateway_memory_id TEXT NOT NULL REFERENCES gateway_memories(id) ON DELETE CASCADE,
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL,
			PRIMARY KEY(project_ident,client_id,local_memory_id)
		);
		CREATE INDEX IF NOT EXISTS idx_gateway_memory_client_links_memory ON gateway_memory_client_links(project_ident,gateway_memory_id);`); err != nil {
		return fmt.Errorf("create gateway memories schema: %w", err)
	}
	columns := map[string]bool{}
	rows, err := tx.QueryContext(ctx, "PRAGMA table_info(gateway_memories)")
	if err != nil {
		return err
	}
	for rows.Next() {
		var cid, notnull, primaryKey int
		var name, kind string
		var defaultValue any
		if err := rows.Scan(&cid, &name, &kind, &notnull, &defaultValue, &primaryKey); err != nil {
			rows.Close()
			return err
		}
		columns[name] = true
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, column := range []string{"concept_hash", "okf_json"} {
		if !columns[column] {
			if _, err := tx.ExecContext(ctx, "ALTER TABLE gateway_memories ADD COLUMN "+column+" TEXT"); err != nil {
				return fmt.Errorf("add gateway_memories.%s: %w", column, err)
			}
		}
	}
	if _, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO amux_go_migrations(version) VALUES(?)", gatewayMemoryMigration); err != nil {
		return fmt.Errorf("record gateway memory migration: %w", err)
	}
	return nil
}

const gatewayMemorySelect = `SELECT id,project_ident,server_revision,content,memory_type,tags,content_hash,
	concept_hash,okf_json,source_agent_id,source_hostname,source_client,source_client_version,
	provenance_json,client_created_at,client_updated_at,created_at,updated_at,tombstoned_at
	FROM gateway_memories`

func scanGatewayMemory(row interface{ Scan(...any) error }) (GatewayMemory, error) {
	var item GatewayMemory
	var tags, okf, provenance sql.NullString
	var tombstonedAt sql.NullInt64
	if err := row.Scan(&item.ID, &item.ProjectIdent, &item.ServerRevision, &item.Content, &item.MemoryType, &tags, &item.ContentHash,
		&item.ConceptHash, &okf, &item.SourceAgentID, &item.SourceHostname, &item.SourceClient, &item.SourceClientVersion,
		&provenance, &item.ClientCreatedAt, &item.ClientUpdatedAt, &item.CreatedAt, &item.UpdatedAt, &tombstonedAt); err != nil {
		return GatewayMemory{}, err
	}
	item.Tags = []string{}
	if tags.Valid {
		_ = json.Unmarshal([]byte(tags.String), &item.Tags)
		if item.Tags == nil {
			item.Tags = []string{}
		}
	}
	if okf.Valid {
		if !json.Valid([]byte(okf.String)) {
			return GatewayMemory{}, fmt.Errorf("decode memory OKF JSON: invalid JSON")
		}
		item.OKF = json.RawMessage(okf.String)
	}
	item.Provenance = any(json.RawMessage("null"))
	if provenance.Valid && json.Valid([]byte(provenance.String)) {
		item.Provenance = json.RawMessage(provenance.String)
	}
	if tombstonedAt.Valid {
		item.TombstonedAt = &tombstonedAt.Int64
		item.Tombstone = true
	}
	return item, nil
}

// GatewayMemoryCriteria specifies caller-selected filters and result bound.
type GatewayMemoryCriteria struct {
	TextPattern, MemoryType, TagPattern string
	SinceRevision                       *int64
	IncludeTombstones                   bool
	Limit                               uint64
}

// SearchRecords reads the selected records in updated-time order.
func (t *GatewayMemoryTx) SearchRecords(ctx context.Context, project string, criteria GatewayMemoryCriteria) ([]GatewayMemory, error) {
	query := gatewayMemorySelect + ` WHERE project_ident=?`
	args := []any{project}
	if !criteria.IncludeTombstones {
		query += ` AND tombstoned_at IS NULL`
	}
	if criteria.SinceRevision != nil {
		query += ` AND server_revision>?`
		args = append(args, *criteria.SinceRevision)
	}
	if criteria.MemoryType != "" {
		query += ` AND memory_type=?`
		args = append(args, criteria.MemoryType)
	}
	if criteria.TagPattern != "" {
		query += ` AND tags LIKE ?`
		args = append(args, criteria.TagPattern)
	}
	if criteria.TextPattern != "" {
		query += ` AND (id LIKE ? OR content LIKE ? OR memory_type LIKE ? OR tags LIKE ? OR content_hash LIKE ? OR COALESCE(source_agent_id,'') LIKE ? OR COALESCE(source_hostname,'') LIKE ? OR COALESCE(source_client,'') LIKE ? OR COALESCE(provenance_json,'') LIKE ?)`
		for range 9 {
			args = append(args, criteria.TextPattern)
		}
	}
	query += ` ORDER BY updated_at DESC,server_revision DESC LIMIT ?`
	args = append(args, criteria.Limit)
	return t.memoryRecords(ctx, query, args...)
}

// RecordsAfterRevision reads a bounded page in revision order.
func (t *GatewayMemoryTx) RecordsAfterRevision(ctx context.Context, project string, since int64, tombstones bool, limit uint64) ([]GatewayMemory, error) {
	query := gatewayMemorySelect + ` WHERE project_ident=? AND server_revision>?`
	if !tombstones {
		query += ` AND tombstoned_at IS NULL`
	}
	query += ` ORDER BY server_revision ASC LIMIT ?`
	return t.memoryRecords(ctx, query, project, since, limit)
}
func (t *GatewayMemoryTx) memoryRecords(ctx context.Context, query string, args ...any) ([]GatewayMemory, error) {
	rows, err := t.tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	records := []GatewayMemory{}
	for rows.Next() {
		record, err := scanGatewayMemory(rows)
		if err != nil {
			return nil, err
		}
		records = append(records, record)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return records, nil
}

// GatewayMemoryVersion contains the persisted fields needed to compare revisions.
type GatewayMemoryVersion struct {
	Revision    int64
	ContentHash string
	UpdatedAt   int64
}

func (t *GatewayMemoryTx) MemoryVersion(ctx context.Context, project, id string) (GatewayMemoryVersion, bool, error) {
	var version GatewayMemoryVersion
	err := t.tx.QueryRowContext(ctx, `SELECT server_revision,content_hash,updated_at FROM gateway_memories WHERE project_ident=? AND id=?`, project, id).Scan(&version.Revision, &version.ContentHash, &version.UpdatedAt)
	if err == sql.ErrNoRows {
		return GatewayMemoryVersion{}, false, nil
	}
	return version, err == nil, err
}

// GatewayMemoryProjectRow contains fields used for project-level discovery.
type GatewayMemoryProjectRow struct {
	ProjectIdent   string
	MemoryCount    int64
	ServerRevision int64
}

func (s *Store) GatewayMemoryProjectRows(ctx context.Context) ([]GatewayMemoryProjectRow, error) {
	return gatewayMemoryProjectRows(ctx, s.db)
}

func (t *GatewayMemoryTx) ProjectRows(ctx context.Context) ([]GatewayMemoryProjectRow, error) {
	return gatewayMemoryProjectRows(ctx, t.tx)
}

func gatewayMemoryProjectRows(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}) ([]GatewayMemoryProjectRow, error) {
	rows, err := db.QueryContext(ctx, `SELECT c.project_ident,COUNT(m.id) FILTER (WHERE m.tombstoned_at IS NULL),c.revision FROM gateway_memory_clocks c LEFT JOIN gateway_memories m ON m.project_ident=c.project_ident GROUP BY c.project_ident,c.revision ORDER BY c.project_ident ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	projects := []GatewayMemoryProjectRow{}
	for rows.Next() {
		var row GatewayMemoryProjectRow
		if err := rows.Scan(&row.ProjectIdent, &row.MemoryCount, &row.ServerRevision); err != nil {
			return nil, err
		}
		projects = append(projects, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return projects, nil
}
