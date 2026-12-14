package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

// GatewayMemoryTx exposes record and link persistence within one transaction.
type GatewayMemoryTx struct{ tx *sql.Tx }

// WithGatewayMemoryTx commits all writes only when fn completes successfully.
func (s *Store) WithGatewayMemoryTx(ctx context.Context, fn func(*GatewayMemoryTx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if execution, ok := ctx.Value(actionExecutionKey{}).(actionExecution); ok {
		if _, err := validateActionOwner(ctx, tx, execution.origin, execution.conversation); err != nil {
			return err
		}
	}
	if err := fn(&GatewayMemoryTx{tx: tx}); err != nil {
		return err
	}
	return tx.Commit()
}
func (t *GatewayMemoryTx) ProjectExists(ctx context.Context, project string) (bool, error) {
	var exists bool
	err := t.tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM projects WHERE ident=?)`, project).Scan(&exists)
	return exists, err
}
func (t *GatewayMemoryTx) InsertProjectIfMissing(ctx context.Context, project Project) error {
	_, err := t.tx.ExecContext(ctx, `INSERT INTO projects(ident,channel_name,room_id,created_at,kind) VALUES(?,?,?,?,?) ON CONFLICT(ident) DO NOTHING`, project.Ident, project.ChannelName, project.RoomID, project.CreatedAt, project.Kind)
	return err
}
func (t *GatewayMemoryTx) Memory(ctx context.Context, project, id string) (GatewayMemory, bool, error) {
	record, err := scanGatewayMemory(t.tx.QueryRowContext(ctx, gatewayMemorySelect+` WHERE project_ident=? AND id=?`, project, id))
	if errors.Is(err, sql.ErrNoRows) {
		return GatewayMemory{}, false, nil
	}
	return record, err == nil, err
}
func (t *GatewayMemoryTx) ActiveMemoryByHash(ctx context.Context, project, hash string) (GatewayMemory, bool, error) {
	record, err := scanGatewayMemory(t.tx.QueryRowContext(ctx, gatewayMemorySelect+` WHERE project_ident=? AND content_hash=? AND tombstoned_at IS NULL ORDER BY server_revision LIMIT 1`, project, hash))
	if errors.Is(err, sql.ErrNoRows) {
		return GatewayMemory{}, false, nil
	}
	return record, err == nil, err
}
func (t *GatewayMemoryTx) LinkedMemoryID(ctx context.Context, project, client, local string) (string, error) {
	var id string
	err := t.tx.QueryRowContext(ctx, `SELECT gateway_memory_id FROM gateway_memory_client_links WHERE project_ident=? AND client_id=? AND local_memory_id=?`, project, client, local).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}
func (t *GatewayMemoryTx) Revision(ctx context.Context, project string) (int64, error) {
	var revision int64
	err := t.tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT revision FROM gateway_memory_clocks WHERE project_ident=?),0)`, project).Scan(&revision)
	return revision, err
}
func (t *GatewayMemoryTx) SaveLink(ctx context.Context, project, client, local, id string, now int64) error {
	_, err := t.tx.ExecContext(ctx, `INSERT INTO gateway_memory_client_links(project_ident,client_id,local_memory_id,gateway_memory_id,created_at,updated_at) VALUES(?,?,?,?,?,?) ON CONFLICT(project_ident,client_id,local_memory_id) DO UPDATE SET gateway_memory_id=excluded.gateway_memory_id,updated_at=excluded.updated_at`, project, client, local, id, now, now)
	return err
}
func memoryJSON(value any) (any, error) {
	if value == nil {
		return nil, nil
	}
	if raw, ok := value.(json.RawMessage); ok {
		return string(raw), nil
	}
	data, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return string(data), nil
}

// UpdateMemoryState stores revision, source and lifecycle fields only.
func (t *GatewayMemoryTx) UpdateMemoryState(ctx context.Context, record GatewayMemory) error {
	result, err := t.tx.ExecContext(ctx, `UPDATE gateway_memories SET server_revision=?,source_agent_id=?,source_hostname=?,source_client=?,source_client_version=?,updated_at=?,tombstoned_at=? WHERE project_ident=? AND id=?`, record.ServerRevision, record.SourceAgentID, record.SourceHostname, record.SourceClient, record.SourceClientVersion, record.UpdatedAt, record.TombstonedAt, record.ProjectIdent, record.ID)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return sql.ErrNoRows
	}
	return t.FloorMemoryRevision(ctx, record.ProjectIdent, record.ServerRevision)
}
func memoryRecordValues(record GatewayMemory) (any, any, any, error) {
	tags, err := memoryJSON(record.Tags)
	if err != nil {
		return nil, nil, nil, err
	}
	var okf any
	if len(record.OKF) > 0 {
		okf = string(record.OKF)
	}
	provenance, err := memoryJSON(record.Provenance)
	return tags, okf, provenance, err
}

// InsertMemory stores a complete new record. Callers provide IDs and revisions.
func (t *GatewayMemoryTx) InsertMemory(ctx context.Context, record GatewayMemory) error {
	tags, okf, provenance, err := memoryRecordValues(record)
	if err != nil {
		return err
	}
	_, err = t.tx.ExecContext(ctx, `INSERT INTO gateway_memories(id,project_ident,server_revision,content,memory_type,tags,content_hash,concept_hash,okf_json,source_agent_id,source_hostname,source_client,source_client_version,provenance_json,client_created_at,client_updated_at,created_at,updated_at,tombstoned_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, record.ID, record.ProjectIdent, record.ServerRevision, record.Content, record.MemoryType, tags, record.ContentHash, record.ConceptHash, okf, record.SourceAgentID, record.SourceHostname, record.SourceClient, record.SourceClientVersion, provenance, record.ClientCreatedAt, record.ClientUpdatedAt, record.CreatedAt, record.UpdatedAt, record.TombstonedAt)
	if err != nil {
		return err
	}
	return t.FloorMemoryRevision(ctx, record.ProjectIdent, record.ServerRevision)
}

// UpdateMemory stores a complete existing record.
func (t *GatewayMemoryTx) UpdateMemory(ctx context.Context, record GatewayMemory) error {
	tags, okf, provenance, err := memoryRecordValues(record)
	if err != nil {
		return err
	}
	result, err := t.tx.ExecContext(ctx, `UPDATE gateway_memories SET server_revision=?,content=?,memory_type=?,tags=?,content_hash=?,concept_hash=?,okf_json=?,source_agent_id=?,source_hostname=?,source_client=?,source_client_version=?,provenance_json=?,client_created_at=?,client_updated_at=?,created_at=?,updated_at=?,tombstoned_at=? WHERE project_ident=? AND id=?`, record.ServerRevision, record.Content, record.MemoryType, tags, record.ContentHash, record.ConceptHash, okf, record.SourceAgentID, record.SourceHostname, record.SourceClient, record.SourceClientVersion, provenance, record.ClientCreatedAt, record.ClientUpdatedAt, record.CreatedAt, record.UpdatedAt, record.TombstonedAt, record.ProjectIdent, record.ID)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return sql.ErrNoRows
	}
	return t.FloorMemoryRevision(ctx, record.ProjectIdent, record.ServerRevision)
}
