package storage

import (
	"context"
	"database/sql"
	"errors"
)

// MoveMemory changes a record's scope and current payload while preserving its
// stable ID and access counter. Both scope clocks, search data, and the old
// scope's client links are updated in the caller's transaction.
func (t *GatewayMemoryTx) MoveMemory(ctx context.Context, sourceProject, targetProject, id string, expectedRevision, sourceRevision, targetRevision int64, moved GatewayMemory) error {
	if sourceProject == "" || targetProject == "" || sourceProject == targetProject || id == "" || expectedRevision < 1 || sourceRevision < 1 || targetRevision < 1 || moved.ID != id || moved.ProjectIdent != targetProject || moved.ServerRevision != targetRevision || moved.TombstonedAt != nil || moved.Tombstone {
		return errors.New("invalid gateway memory move")
	}
	var exists bool
	if err := t.tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM projects WHERE ident=?)`, targetProject).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return sql.ErrNoRows
	}
	if err := t.InvalidateMemorySearch(ctx, id); err != nil {
		return err
	}
	tags, okf, provenance, err := memoryRecordValues(moved)
	if err != nil {
		return err
	}
	result, err := t.tx.ExecContext(ctx, `UPDATE gateway_memories SET project_ident=?,server_revision=?,content=?,memory_type=?,tags=?,content_hash=?,concept_hash=?,okf_json=?,source_agent_id=?,source_hostname=?,source_client=?,source_client_version=?,provenance_json=?,client_created_at=?,client_updated_at=?,created_at=?,updated_at=?,tombstoned_at=NULL WHERE project_ident=? AND id=? AND server_revision=? AND tombstoned_at IS NULL`, targetProject, targetRevision, moved.Content, moved.MemoryType, tags, moved.ContentHash, moved.ConceptHash, okf, moved.SourceAgentID, moved.SourceHostname, moved.SourceClient, moved.SourceClientVersion, provenance, moved.ClientCreatedAt, moved.ClientUpdatedAt, moved.CreatedAt, moved.UpdatedAt, sourceProject, id, expectedRevision)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return sql.ErrNoRows
	}
	if _, err := t.tx.ExecContext(ctx, `DELETE FROM gateway_memory_client_links WHERE project_ident=? AND gateway_memory_id=?`, sourceProject, id); err != nil {
		return err
	}
	if err := t.FloorMemoryRevision(ctx, sourceProject, sourceRevision); err != nil {
		return err
	}
	return t.FloorMemoryRevision(ctx, targetProject, targetRevision)
}
