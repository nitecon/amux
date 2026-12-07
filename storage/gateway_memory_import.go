package storage

import (
	"context"
	"database/sql"
	"errors"
)

// MemoryByID reads a canonical record without selecting a project.
func (t *GatewayMemoryTx) MemoryByID(ctx context.Context, id string) (GatewayMemory, bool, error) {
	record, err := scanGatewayMemory(t.tx.QueryRowContext(ctx, gatewayMemorySelect+` WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return GatewayMemory{}, false, nil
	}
	return record, err == nil, err
}

// AddMemoryAccess applies a caller-computed contribution to a live record.
func (t *GatewayMemoryTx) AddMemoryAccess(ctx context.Context, project, id string, count int64) error {
	_, err := t.tx.ExecContext(ctx, `INSERT INTO gateway_memory_access(memory_id,access_count,baseline_known)
 SELECT id,?,0 FROM gateway_memories WHERE project_ident=? AND id=? AND tombstoned_at IS NULL
 ON CONFLICT(memory_id) DO UPDATE SET access_count=gateway_memory_access.access_count+excluded.access_count`, count, project, id)
	return err
}
