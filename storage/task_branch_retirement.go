package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

const taskBranchRetirementMigration = 50

var (
	ErrTaskBranchRetiring = errors.New("task branch retirement is in progress")
	ErrTaskBranchRetired  = errors.New("task checkout references a retired branch")
)

func migrateTaskBranchRetirements(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS task_branch_retirements (
 task_id TEXT PRIMARY KEY REFERENCES tasks(id) ON DELETE CASCADE,
 project_ident TEXT NOT NULL, branch TEXT NOT NULL, expected_commit TEXT NOT NULL,
 state TEXT NOT NULL CHECK(state IN ('pending','completed','cancelled')),
 updated_at INTEGER NOT NULL DEFAULT (unixepoch()));
 INSERT OR IGNORE INTO amux_go_migrations(version) VALUES(?)`, taskBranchRetirementMigration)
	return err
}

// CheckTaskBranchRetirement rejects new bindings to a branch whose retirement
// is pending or complete. Call it inside the binding write transaction.
func CheckTaskBranchRetirement(ctx context.Context, tx *sql.Tx, repository string, branches ...string) error {
	for _, branch := range branches {
		if branch == "" {
			continue
		}
		var state, commit string
		err := tx.QueryRowContext(ctx, `SELECT r.state,r.expected_commit FROM task_branch_retirements r
 JOIN task_checkout_bindings b ON b.task_id=r.task_id
 WHERE b.repository=? AND r.branch=? AND r.state IN ('pending','completed') LIMIT 1`, repository, branch).Scan(&state, &commit)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		if state == "pending" {
			return ErrTaskBranchRetiring
		}
		return fmt.Errorf("%w: refs/heads/%s at %s", ErrTaskBranchRetired, branch, commit)
	}
	return nil
}

func checkTaskRetirementPending(ctx context.Context, tx *sql.Tx, taskID string) error {
	var exists bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM task_branch_retirements WHERE task_id=? AND state='pending')`, taskID).Scan(&exists)
	if err != nil {
		return err
	}
	if exists {
		return ErrTaskBranchRetiring
	}
	return nil
}
