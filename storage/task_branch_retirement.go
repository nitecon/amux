package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/nitecon/amux/worker/identity/agent"
)

const taskBranchRetirementMigration = 50

var (
	ErrTaskBranchRetiring           = errors.New("task branch retirement is in progress")
	ErrTaskBranchRetired            = errors.New("task checkout references a retired branch")
	ErrTaskBranchRetirementConflict = errors.New("task branch retirement no longer matches task state")
)

type TaskBranchRetirement struct {
	Project        string `json:"project_ident"`
	TaskID         string `json:"task_id"`
	Branch         string `json:"branch"`
	ExpectedCommit string `json:"expected_commit"`
	State          string `json:"state"`
}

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

// BeginTaskBranchRetirement durably fences new child/binding work before the
// caller attempts an expected-tip remote delete. Repeating the same intent is
// safe after a crash.
func (s *Store) BeginTaskBranchRetirement(ctx context.Context, project, id, branch, expectedCommit string, actor *agent.Origin) (*TaskBranchRetirement, error) {
	var result *TaskBranchRetirement
	err := s.taskMutation(ctx, actor, func(tx *sql.Tx, _ *agent.Origin) error {
		task, err := readTask(ctx, tx, project, id)
		if err != nil {
			return err
		}
		if task == nil {
			return ErrTaskNotFound
		}
		binding, err := readTaskCheckoutBinding(ctx, tx, project, id)
		if err != nil {
			return err
		}
		if task.Status != "done" || task.MergedCommit == "" || task.Submission == nil || task.Submission.Large ||
			binding == nil || !binding.Published || binding.Branch != branch || branch == binding.DefaultBranch ||
			task.Submission.Branch != branch || task.Submission.Remote != binding.Remote || task.Submission.Commit != expectedCommit {
			return ErrTaskBranchRetirementConflict
		}
		var open int
		if err := tx.QueryRowContext(ctx, `WITH RECURSIVE descendants(id) AS (
 SELECT child_id FROM task_subtasks WHERE parent_id=?
 UNION ALL SELECT s.child_id FROM task_subtasks s JOIN descendants d ON s.parent_id=d.id
) SELECT COUNT(*) FROM descendants d JOIN tasks t ON t.id=d.id WHERE t.status NOT IN ('done','cancelled')`, id).Scan(&open); err != nil {
			return err
		}
		if open != 0 {
			return ErrTaskBranchRetirementConflict
		}
		var referenced int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks t
 JOIN task_checkout_bindings b ON b.task_id=t.id
 LEFT JOIN task_checkout_resolution r ON r.task_id=t.id
 LEFT JOIN task_checkout_commits c ON c.task_id=t.id
 LEFT JOIN task_integrations i ON i.task_id=t.id
		 WHERE t.id<>? AND b.repository=?
 AND (COALESCE(r.base_branch,'')=? OR COALESCE(r.integration_target,'')=? OR COALESCE(c.branch,'')=?)
 AND (t.status NOT IN ('done','cancelled') OR COALESCE(i.pending,0)=1)`, id, binding.Repository, branch, branch, branch).Scan(&referenced); err != nil {
			return err
		}
		if referenced != 0 {
			return ErrTaskBranchRetirementConflict
		}
		var existing TaskBranchRetirement
		err = tx.QueryRowContext(ctx, `SELECT project_ident,task_id,branch,expected_commit,state FROM task_branch_retirements WHERE task_id=?`, id).
			Scan(&existing.Project, &existing.TaskID, &existing.Branch, &existing.ExpectedCommit, &existing.State)
		if err == nil {
			if existing.Project != project || existing.Branch != branch || existing.ExpectedCommit != expectedCommit || existing.State == "cancelled" {
				return ErrTaskBranchRetirementConflict
			}
			result = &existing
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO task_branch_retirements(task_id,project_ident,branch,expected_commit,state) VALUES(?,?,?,?,'pending')`, id, project, branch, expectedCommit)
		if err != nil {
			return err
		}
		result = &TaskBranchRetirement{Project: project, TaskID: id, Branch: branch, ExpectedCommit: expectedCommit, State: "pending"}
		return nil
	})
	return result, err
}

// FinishTaskBranchRetirement records remote deletion only after the caller has
// observed the branch absent (including idempotent already-absent retries).
func (s *Store) FinishTaskBranchRetirement(ctx context.Context, project, id, branch, expectedCommit string, deleted bool, actor *agent.Origin) error {
	return s.taskMutation(ctx, actor, func(tx *sql.Tx, _ *agent.Origin) error {
		state := "completed"
		if !deleted {
			state = "cancelled"
		}
		res, err := tx.ExecContext(ctx, `UPDATE task_branch_retirements SET state=?,updated_at=unixepoch() WHERE project_ident=? AND task_id=? AND branch=? AND expected_commit=? AND state='pending'`, state, project, id, branch, expectedCommit)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 1 {
			return nil
		}
		var existing string
		err = tx.QueryRowContext(ctx, `SELECT state FROM task_branch_retirements WHERE project_ident=? AND task_id=? AND branch=? AND expected_commit=?`, project, id, branch, expectedCommit).Scan(&existing)
		if err != nil {
			return err
		}
		if (deleted && existing == "completed") || (!deleted && existing == "cancelled") {
			return nil
		}
		return fmt.Errorf("%w: state=%s", ErrTaskBranchRetirementConflict, existing)
	})
}

func (s *Store) PendingTaskBranchRetirements(ctx context.Context, project string) ([]TaskBranchRetirement, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT project_ident,task_id,branch,expected_commit,state FROM task_branch_retirements WHERE project_ident=? AND state='pending' ORDER BY task_id`, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []TaskBranchRetirement
	for rows.Next() {
		var item TaskBranchRetirement
		if err := rows.Scan(&item.Project, &item.TaskID, &item.Branch, &item.ExpectedCommit, &item.State); err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}
