package storage

import (
	"context"
	"database/sql"
	"errors"
)

const gatewayKnowledgeAccessMigration = 56

type GatewayKnowledgeAccess struct {
	Count         int64
	BaselineKnown bool
}

func migrateGatewayKnowledgeAccess(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS gateway_knowledge_access (
 project_ident TEXT NOT NULL REFERENCES projects(ident) ON DELETE CASCADE,
 resource_uri TEXT NOT NULL,
 access_count INTEGER NOT NULL CHECK(typeof(access_count)='integer' AND access_count >= 0),
 baseline_known INTEGER NOT NULL CHECK(typeof(baseline_known)='integer' AND baseline_known IN (0,1)),
 PRIMARY KEY(project_ident, resource_uri)
);
CREATE TABLE IF NOT EXISTS gateway_knowledge_access_imports (
 project_ident TEXT NOT NULL,
 resource_uri TEXT NOT NULL,
 source_namespace TEXT NOT NULL,
 source_resource_id TEXT NOT NULL,
 latest_count INTEGER NOT NULL CHECK(typeof(latest_count)='integer' AND latest_count >= 0),
 PRIMARY KEY(project_ident, resource_uri, source_namespace, source_resource_id),
 FOREIGN KEY(project_ident, resource_uri) REFERENCES gateway_knowledge_access(project_ident, resource_uri) ON DELETE CASCADE
);
INSERT OR IGNORE INTO amux_go_migrations(version) VALUES(?)`, gatewayKnowledgeAccessMigration)
	return err
}

func (t *GatewayMemoryTx) KnowledgeAccess(ctx context.Context, project, uri string) (GatewayKnowledgeAccess, bool, error) {
	var value GatewayKnowledgeAccess
	err := t.tx.QueryRowContext(ctx, `SELECT access_count,baseline_known FROM gateway_knowledge_access WHERE project_ident=? AND resource_uri=?`, project, uri).Scan(&value.Count, &value.BaselineKnown)
	if errors.Is(err, sql.ErrNoRows) {
		return GatewayKnowledgeAccess{}, false, nil
	}
	return value, err == nil, err
}

func (t *GatewayMemoryTx) InsertKnowledgeAccess(ctx context.Context, project, uri string, value GatewayKnowledgeAccess) error {
	_, err := t.tx.ExecContext(ctx, `INSERT INTO gateway_knowledge_access(project_ident,resource_uri,access_count,baseline_known) VALUES(?,?,?,?)`, project, uri, value.Count, value.BaselineKnown)
	return err
}

func (t *GatewayMemoryTx) SetKnowledgeAccess(ctx context.Context, project, uri string, value GatewayKnowledgeAccess) (bool, error) {
	result, err := t.tx.ExecContext(ctx, `UPDATE gateway_knowledge_access SET access_count=?,baseline_known=? WHERE project_ident=? AND resource_uri=?`, value.Count, value.BaselineKnown, project, uri)
	return knowledgeAccessChanged(result, err)
}

func (t *GatewayMemoryTx) IncrementKnowledgeAccess(ctx context.Context, project, uri string) (bool, error) {
	result, err := t.tx.ExecContext(ctx, `UPDATE gateway_knowledge_access SET access_count=access_count+1 WHERE project_ident=? AND resource_uri=?`, project, uri)
	return knowledgeAccessChanged(result, err)
}

func (t *GatewayMemoryTx) DeleteKnowledgeAccess(ctx context.Context, project, uri string) (bool, error) {
	result, err := t.tx.ExecContext(ctx, `DELETE FROM gateway_knowledge_access WHERE project_ident=? AND resource_uri=?`, project, uri)
	return knowledgeAccessChanged(result, err)
}

func knowledgeAccessChanged(result sql.Result, err error) (bool, error) {
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

func (t *GatewayMemoryTx) KnowledgeAccessImport(ctx context.Context, project, uri, namespace, sourceID string) (int64, bool, error) {
	var count int64
	err := t.tx.QueryRowContext(ctx, `SELECT latest_count FROM gateway_knowledge_access_imports WHERE project_ident=? AND resource_uri=? AND source_namespace=? AND source_resource_id=?`, project, uri, namespace, sourceID).Scan(&count)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	return count, err == nil, err
}

func (t *GatewayMemoryTx) UpsertKnowledgeAccessImport(ctx context.Context, project, uri, namespace, sourceID string, count int64) error {
	_, err := t.tx.ExecContext(ctx, `INSERT INTO gateway_knowledge_access_imports(project_ident,resource_uri,source_namespace,source_resource_id,latest_count) VALUES(?,?,?,?,?) ON CONFLICT(project_ident,resource_uri,source_namespace,source_resource_id) DO UPDATE SET latest_count=excluded.latest_count`, project, uri, namespace, sourceID, count)
	return err
}
