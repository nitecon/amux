package storage

import (
	"context"
	"database/sql"
)

const gatewayMemoryClockMigration = 55

func migrateGatewayMemoryClock(ctx context.Context, tx *sql.Tx) error {
	var done bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM amux_go_migrations WHERE version=?)`, gatewayMemoryClockMigration).Scan(&done); err != nil || done {
		return err
	}
	_, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS gateway_memory_clocks(project_ident TEXT PRIMARY KEY REFERENCES projects(ident) ON DELETE CASCADE, revision INTEGER NOT NULL);
INSERT OR IGNORE INTO gateway_memory_clocks SELECT project_ident,MAX(server_revision) FROM gateway_memories GROUP BY project_ident;
UPDATE gateway_memory_clocks SET revision=MAX(revision,COALESCE((SELECT MAX(server_revision) FROM gateway_memories WHERE project_ident=gateway_memory_clocks.project_ident),0));
DELETE FROM gateway_memory_segments_fts WHERE rowid IN (SELECT s.id FROM gateway_memory_search_segments s JOIN gateway_memories m ON m.id=s.memory_id WHERE m.tombstoned_at IS NOT NULL);
DELETE FROM gateway_memories WHERE tombstoned_at IS NOT NULL;
INSERT INTO amux_go_migrations(version) VALUES(55)`)
	return err
}

// FloorMemoryRevision advances the scope clock to at least revision.
func (t *GatewayMemoryTx) FloorMemoryRevision(ctx context.Context, project string, revision int64) error {
	_, err := t.tx.ExecContext(ctx, `INSERT INTO gateway_memory_clocks(project_ident,revision) VALUES(?,?) ON CONFLICT(project_ident) DO UPDATE SET revision=MAX(revision,excluded.revision)`, project, revision)
	return err
}

// DeleteMemory removes a scoped record and its derived data, advancing the clock.
func (t *GatewayMemoryTx) DeleteMemory(ctx context.Context, project, id string, revision int64) error {
	if _, exists, err := t.Memory(ctx, project, id); err != nil {
		return err
	} else if !exists {
		return sql.ErrNoRows
	}
	if err := t.InvalidateMemorySearch(ctx, id); err != nil {
		return err
	}
	result, err := t.tx.ExecContext(ctx, `DELETE FROM gateway_memories WHERE project_ident=? AND id=?`, project, id)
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
	return t.FloorMemoryRevision(ctx, project, revision)
}
