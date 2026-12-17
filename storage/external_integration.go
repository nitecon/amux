package storage

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/nitecon/amux/worker/identity/agent"
)

type IntegrationCandidate struct {
	TaskID     string `json:"task_id"`
	Revision   int64  `json:"revision"`
	Repository string `json:"repository"`
	Commit     string `json:"commit"`
	Target     string `json:"target"`
}

const integrationCandidateSelect = `SELECT t.id, COALESCE(r.revision,0), b.repository,
 COALESCE(i.withdrawn_submission_commit,json_extract(i.submission_json,'$.commit')),json_extract(i.submission_json,'$.target')
 FROM task_integrations i JOIN tasks t ON t.id=i.task_id JOIN task_checkout_bindings b ON b.task_id=t.id
 LEFT JOIN task_revisions r ON r.task_id=t.id
 WHERE t.project_ident=? AND i.merged_commit IS NULL AND i.pending=0 AND b.published=1
 AND t.status NOT IN ('done','cancelled') AND NOT EXISTS(SELECT 1 FROM task_integrations e WHERE e.evaluation_id=t.id)`

func (s *Store) IntegrationCandidates(ctx context.Context, project string) ([]IntegrationCandidate, error) {
	rows, err := s.db.QueryContext(ctx, integrationCandidateSelect+" ORDER BY t.id", project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []IntegrationCandidate
	for rows.Next() {
		var c IntegrationCandidate
		if err := rows.Scan(&c.TaskID, &c.Revision, &c.Repository, &c.Commit, &c.Target); err != nil {
			return nil, err
		}
		items = append(items, c)
	}
	return items, rows.Err()
}

// RecordExternalIntegration accepts a host's verified target observation only
// while the exact task revision and submission are still awaiting integration.
func (s *Store) RecordExternalIntegration(ctx context.Context, project string, c IntegrationCandidate, tip string) error {
	if !gitCommitSHA.MatchString(tip) {
		return fmt.Errorf("%w: invalid integration commit", ErrTaskConflict)
	}
	return s.taskMutation(ctx, nil, func(tx *sql.Tx, _ *agent.Origin) error {
		var current IntegrationCandidate
		err := tx.QueryRowContext(ctx, integrationCandidateSelect+" AND t.id=?", project, c.TaskID).Scan(&current.TaskID, &current.Revision, &current.Repository, &current.Commit, &current.Target)
		if err == sql.ErrNoRows {
			return nil
		}
		if err != nil {
			return err
		}
		if current != c {
			return fmt.Errorf("%w: submission changed during verification", ErrTaskConflict)
		}
		// Restore the submission only within the transaction that also records the
		// merged commit. No reader can ever see a withdrawn commit pending a merge.
		if _, err := tx.ExecContext(ctx, "UPDATE task_integrations SET withdrawn_submission_commit=NULL WHERE task_id=?", c.TaskID); err != nil {
			return err
		}
		t, err := readTask(ctx, tx, project, c.TaskID)
		if err != nil {
			return err
		}
		if err := retireSubmissionReviews(ctx, tx, t); err != nil {
			return err
		}
		_, err = recordIntegratedCommit(ctx, tx, t, &TaskMergeResult{SubmissionCommit: c.Commit, MergedCommit: tip}, nil, s.routerReviews.Load())
		return err
	})
}
