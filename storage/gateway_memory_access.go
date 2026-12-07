package storage

import (
	"context"
	"database/sql"
	"errors"
)

const gatewayMemoryAccessMigration = 54

// GatewayMemoryAccess records observed gateway reads; an unknown baseline
// means earlier reads may have occurred before this counter existed.
type GatewayMemoryAccess struct {
	Count         int64
	BaselineKnown bool
}

func migrateGatewayMemoryAccess(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS gateway_memory_access (
 memory_id TEXT PRIMARY KEY REFERENCES gateway_memories(id) ON DELETE CASCADE,
 access_count INTEGER NOT NULL CHECK(typeof(access_count)='integer' AND access_count >= 0),
 baseline_known INTEGER NOT NULL CHECK(baseline_known IN (0,1))
);
INSERT OR IGNORE INTO amux_go_migrations(version) VALUES(?)`, gatewayMemoryAccessMigration)
	return err
}

// InitializeMemoryAccess creates the supplied zero baseline for a live record.
// Existing rows are never replaced.
func (t *GatewayMemoryTx) InitializeMemoryAccess(ctx context.Context, project, id string, baselineKnown bool) error {
	_, err := t.tx.ExecContext(ctx, `INSERT INTO gateway_memory_access(memory_id,access_count,baseline_known)
 SELECT id,0,? FROM gateway_memories WHERE project_ident=? AND id=? AND tombstoned_at IS NULL
 ON CONFLICT(memory_id) DO NOTHING`, baselineKnown, project, id)
	return err
}

// IncrementMemoryAccess increments the counter only for a live scoped record.
// A record with no prior counter retains an unknown baseline.
func (t *GatewayMemoryTx) IncrementMemoryAccess(ctx context.Context, project, id string) (bool, error) {
	result, err := t.tx.ExecContext(ctx, `INSERT INTO gateway_memory_access(memory_id,access_count,baseline_known)
 SELECT id,1,0 FROM gateway_memories WHERE project_ident=? AND id=? AND tombstoned_at IS NULL
 ON CONFLICT(memory_id) DO UPDATE SET access_count=gateway_memory_access.access_count+1`, project, id)
	if err != nil {
		return false, err
	}
	changed, err := result.RowsAffected()
	return changed == 1, err
}

// MemoryAccess loads the counter for a live scoped record. A missing counter
// is reported as zero with an unknown baseline, distinct from a missing record.
func (t *GatewayMemoryTx) MemoryAccess(ctx context.Context, project, id string) (GatewayMemoryAccess, bool, error) {
	var result GatewayMemoryAccess
	err := t.tx.QueryRowContext(ctx, `SELECT COALESCE(a.access_count,0),COALESCE(a.baseline_known,0)
 FROM gateway_memories m LEFT JOIN gateway_memory_access a ON a.memory_id=m.id
 WHERE m.project_ident=? AND m.id=? AND m.tombstoned_at IS NULL`, project, id).Scan(&result.Count, &result.BaselineKnown)
	if errors.Is(err, sql.ErrNoRows) {
		return GatewayMemoryAccess{}, false, nil
	}
	return result, err == nil, err
}
