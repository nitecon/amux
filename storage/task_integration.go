package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/nitecon/amux/worker/identity/agent"
)

// TaskSubmission identifies the exact published work presented for review.
type TaskSubmission struct {
	Commit string `json:"commit"`
	Remote string `json:"remote"`
	Branch string `json:"branch"`
	Target string `json:"target"`
	Large  bool   `json:"large"`
}

type TaskMergeResult struct {
	SubmissionCommit string `json:"submission_commit"`
	MergedCommit     string `json:"merged_commit"`
}

var gitCommitSHA = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

func recordTaskSubmission(ctx context.Context, tx *sql.Tx, t *Task, update TaskWorkflowUpdate) error {
	submission := update.Submission
	if update.SubmissionCommentID == "" {
		if submission == nil {
			return nil
		}
		return fmt.Errorf("%w: a submission needs its published result comment", ErrTaskConflict)
	}
	binding, err := readTaskCheckoutBinding(ctx, tx, t.ProjectIdent, t.ID)
	if err != nil {
		return err
	}
	if binding == nil && submission == nil {
		return nil
	}
	if binding == nil || !binding.Published || submission == nil || !gitCommitSHA.MatchString(submission.Commit) ||
		submission.Remote != binding.Remote || submission.Branch != binding.Branch || submission.Large != binding.LargeRepository {
		return fmt.Errorf("%w: submission does not match the published task checkout", ErrTaskConflict)
	}
	if !binding.LargeRepository {
		large, err := isLargeProjectRepository(ctx, tx, t.ProjectIdent, binding.Repository)
		if err != nil {
			return err
		}
		if large {
			return fmt.Errorf("%w: the project now uses the default branch", ErrTaskConflict)
		}
	}
	var matches bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM task_comments WHERE id=? AND substr(content,1,?)=?)",
		update.SubmissionCommentID, len("Work submitted: ")+len(submission.Commit)+1, "Work submitted: "+submission.Commit+"\n").Scan(&matches); err != nil {
		return err
	}
	if !matches {
		return fmt.Errorf("%w: the submission comment does not identify the supplied commit", ErrTaskConflict)
	}
	if submission.Target != binding.IntegrationTarget {
		return fmt.Errorf("%w: submission target does not match the task integration branch", ErrTaskConflict)
	}
	if t.MergePending {
		return fmt.Errorf("%w: finish the integration workflow for this task", ErrTaskConflict)
	}
	raw, err := json.Marshal(submission)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO task_integrations(task_id, submission_json, pending) VALUES(?,?,?)
 ON CONFLICT(task_id) DO UPDATE SET submission_json=excluded.submission_json,pending=excluded.pending,withdrawn_submission_commit=NULL,merged_commit=NULL,evaluation_id=NULL`, t.ID, string(raw), t.IntegrationEvaluation)
	return err
}

func pinTaskCheckout(ctx context.Context, tx *sql.Tx, taskID, commit, branch string) error {
	_, err := tx.ExecContext(ctx, "INSERT INTO task_checkout_commits(task_id,commit_sha,branch) VALUES(?,?,?)", taskID, commit, branch)
	return err
}

// retiredSubmissionReviewReason explains a system-retired review to its reviewer.
const retiredSubmissionReviewReason = "review was closed by amux because its source task left code review (reopened, cancelled, completed or integrated); no verdict is needed, stop work on this review"

func retireSubmissionReviews(ctx context.Context, tx *sql.Tx, task *Task) error {
	rows, err := tx.QueryContext(ctx, `SELECT id FROM tasks WHERE status NOT IN ('cancelled','done')
 AND id IN (SELECT review_task_id FROM task_reviews WHERE source_task_id=? AND stage='submission')`, task.ID)
	if err != nil {
		return err
	}
	var retired []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		retired = append(retired, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE tasks SET status='done',done_at=?1,updated_at=MAX(updated_at+1,?1),
 started_at=NULL,owner_origin_json=NULL,owner_agent_id=NULL,review_action=NULL
 WHERE status NOT IN ('cancelled','done') AND id IN (SELECT review_task_id FROM task_reviews WHERE source_task_id=?2 AND stage='submission')`, time.Now().UnixMilli(), task.ID); err != nil {
		return err
	}
	for _, id := range retired {
		comment := fmt.Sprintf("Source task %s left code review: %s.", task.ID, retiredSubmissionReviewReason)
		if _, err := insertTaskComment(ctx, tx, id, "amux", "system", comment, nil, nil); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, "UPDATE task_reviews SET stage='obsolete' WHERE source_task_id=? AND stage='submission'", task.ID); err != nil {
		return err
	}
	return nil
}

func discardTaskSubmission(ctx context.Context, tx *sql.Tx, task *Task) error {
	if err := retireSubmissionReviews(ctx, tx, task); err != nil {
		return err
	}
	if task.Submission != nil && task.MergedCommit == "" {
		_, err := tx.ExecContext(ctx, "UPDATE task_integrations SET withdrawn_submission_commit=?,pending=0 WHERE task_id=?", task.Submission.Commit, task.ID)
		return err
	}
	if task.Submission == nil {
		return nil
	}
	_, err := tx.ExecContext(ctx, "DELETE FROM task_integrations WHERE task_id=?", task.ID)
	return err
}

func requestTaskMerge(ctx context.Context, tx *sql.Tx, t *Task) (*Task, error) {
	if t.MergePending || t.MergedCommit != "" {
		return t, nil
	}
	if t.Status == "user_review" {
		var outstanding bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM task_reviews r JOIN tasks review ON review.id=r.review_task_id
 WHERE r.source_task_id=? AND r.stage='submission' AND review.status!='done')`, t.ID).Scan(&outstanding); err != nil {
			return nil, err
		}
		if outstanding {
			return nil, fmt.Errorf("%w: finish the submission review before integration", ErrTaskConflict)
		}
	}
	if _, err := tx.ExecContext(ctx, "UPDATE task_integrations SET pending=1 WHERE task_id=?", t.ID); err != nil {
		return nil, err
	}
	owner := t.CompletionOwner
	if owner == nil {
		owner = t.OwnerOrigin
	}
	if owner != nil {
		if _, err := tx.ExecContext(ctx, `INSERT INTO amux_review_rework(source_task_id,session_id) VALUES(?,?)
 ON CONFLICT(source_task_id) DO UPDATE SET session_id=excluded.session_id`, t.ID, owner.SessionID); err != nil {
			return nil, err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE tasks SET status='todo',owner_agent_id=NULL,owner_origin_json=NULL,
 started_at=NULL,review_action=NULL,routing_json='{"mode":"auto"}',updated_at=MAX(updated_at+1,?) WHERE id=?`, time.Now().UnixMilli(), t.ID); err != nil {
		return nil, err
	}
	if t.Status == "user_review" {
		if _, err := tx.ExecContext(ctx, fmt.Sprintf(`INSERT INTO task_events(kind,project_ident,canonical_remote,task_json,created_at,origin_json)
 SELECT 'task_unclaimed',t.project_ident,p.canonical_remote,%s,t.updated_at,(SELECT origin_json FROM task_mutation_context WHERE id=1)
 FROM tasks t JOIN projects p ON p.ident=t.project_ident WHERE t.id=?`, taskSnapshotSQL("t")), t.ID); err != nil {
			return nil, err
		}
	}
	return readTask(ctx, tx, t.ProjectIdent, t.ID)
}

func settleTaskMerge(ctx context.Context, tx *sql.Tx, t *Task, result *TaskMergeResult, actor *agent.Origin, routerReviews bool) (*Task, error) {
	if actor == nil || t.OwnerOrigin == nil || *t.OwnerOrigin != *actor || !IsActiveTaskStatus(t.Status) {
		return nil, ErrTaskOwnership
	}
	if !t.MergePending || t.Submission == nil || result.SubmissionCommit != t.Submission.Commit || !gitCommitSHA.MatchString(result.MergedCommit) {
		return nil, fmt.Errorf("%w: the merge does not match the approved submission", ErrTaskConflict)
	}
	return recordIntegratedCommit(ctx, tx, t, result, actor, routerReviews)
}

func recordIntegratedCommit(ctx context.Context, tx *sql.Tx, t *Task, result *TaskMergeResult, actor *agent.Origin, routerReviews bool) (*Task, error) {
	if _, err := tx.ExecContext(ctx, "UPDATE task_integrations SET pending=0,merged_commit=? WHERE task_id=?", result.MergedCommit, t.ID); err != nil {
		return nil, err
	}
	message := fmt.Sprintf("Integrated submission %s into %s at %s.", result.SubmissionCommit, t.Submission.Target, result.MergedCommit)
	if _, err := insertTaskComment(ctx, tx, t.ID, "amux", "system", message, nil, actor); err != nil {
		return nil, err
	}
	t, err := readTask(ctx, tx, t.ProjectIdent, t.ID)
	if err != nil {
		return nil, err
	}
	if t.IntegrationEvaluation {
		return readTask(ctx, tx, t.ProjectIdent, t.ID)
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM amux_review_rework WHERE source_task_id=?", t.ID); err != nil {
		return nil, err
	}
	action := "Waiting for an independent evaluation of the merged changes."
	parked, err := applyTaskWorkflow(ctx, tx, t, TaskWorkflowUpdate{Status: "user_review", ReviewAction: &action, Policy: TaskTransitionPolicy{HumanRequest: actor == nil}}, actor, routerReviews)
	if err != nil {
		return nil, err
	}
	reviews, err := enqueueReviewStages(ctx, tx, parked, parked.UpdatedAt, []string{"integration"})
	if err != nil {
		return nil, err
	}
	if len(reviews) != 1 {
		return nil, fmt.Errorf("%w: the merged submission needs an independent evaluator", ErrTaskConflict)
	}
	if err := pinTaskCheckout(ctx, tx, reviews[0].ID, result.MergedCommit, t.Submission.Target); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE task_integrations SET evaluation_id=? WHERE task_id=?", reviews[0].ID, t.ID); err != nil {
		return nil, err
	}
	return parked, nil
}

func integrationEvaluationSource(ctx context.Context, tx *sql.Tx, project, evaluationID string) (*Task, error) {
	var sourceID string
	err := tx.QueryRowContext(ctx, "SELECT task_id FROM task_integrations WHERE evaluation_id=?", evaluationID).Scan(&sourceID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return readTask(ctx, tx, project, sourceID)
}
