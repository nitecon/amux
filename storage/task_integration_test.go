package storage

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nitecon/amux/fism"
)

func TestHumanCloseWithdrawsSubmissionWithoutNewReviews(t *testing.T) {
	tests := []struct {
		name    string
		pending bool
		router  bool
	}{
		{name: "submission in review"},
		{name: "queued integration with router reviews", pending: true, router: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			s := taskStore(t)
			if tt.router {
				s.UseRouterReviews()
			}
			if err := s.SetPluginEnabled(ctx, "review", !tt.pending); err != nil {
				t.Fatal(err)
			}
			actor := taskActor()
			task := makeTask(t, s, actor)
			if _, err := s.TransitionTask(ctx, "tasks", task.ID, "in_progress", actor); err != nil {
				t.Fatal(err)
			}
			binding := TaskCheckoutBinding{Repository: "example.com/project", Remote: "origin", Branch: "amux/" + task.ID, Prefix: "amux/", DefaultBranch: "main", Published: true}
			if _, err := s.db.ExecContext(ctx, "UPDATE projects SET canonical_remote=? WHERE ident='tasks'", binding.Repository); err != nil {
				t.Fatal(err)
			}
			if _, err := s.BindTaskCheckout(ctx, "tasks", task.ID, binding, actor); err != nil {
				t.Fatal(err)
			}
			sha := strings.Repeat("a", 40)
			comment, err := s.AddTaskComment(ctx, "tasks", task.ID, actor.SessionID, "agent", "Work submitted: "+sha+"\n\nFiles:\n- main.go", nil, actor)
			if err != nil {
				t.Fatal(err)
			}
			_, err = s.UpdateTaskWorkflow(ctx, "tasks", task.ID, TaskWorkflowUpdate{
				Status: "user_review", ReviewAction: ptr("Review the work"), Changeset: json.RawMessage(`["main.go"]`), SubmissionCommentID: comment.ID,
				Submission: &TaskSubmission{Commit: sha, Remote: "origin", Branch: binding.Branch, Target: "main"},
			}, actor)
			if err != nil {
				t.Fatal(err)
			}
			if tt.pending {
				pending, err := s.UpdateTaskWorkflow(ctx, "tasks", task.ID, TaskWorkflowUpdate{Status: "done", Policy: TaskTransitionPolicy{HumanRequest: true}}, nil)
				if err != nil || !pending.MergePending {
					t.Fatalf("queue integration\n Recv: %#v, %v\n Want: merge pending", pending, err)
				}
				if err := s.SetPluginEnabled(ctx, "review", true); err != nil {
					t.Fatal(err)
				}
			}
			closed, err := s.UpdateTaskWorkflow(ctx, "tasks", task.ID, TaskWorkflowUpdate{Status: "done", Policy: TaskTransitionPolicy{HumanRequest: true, Abandon: true}}, nil)
			if err != nil || closed.Status != "done" || closed.MergePending || closed.Submission != nil || closed.TaskType != "software" {
				t.Fatalf("close task\n Recv: %#v, %v\n Want: done with submission withdrawn and software type retained", closed, err)
			}
			var snapshot string
			err = s.db.QueryRowContext(ctx, `SELECT task_json FROM router_task_outbox WHERE kind='completed' AND json_extract(task_json,'$.id')=?`, task.ID).Scan(&snapshot)
			if err != nil {
				t.Fatal(err)
			}
			payload, err := marshalRouterTaskPayload(routerTaskOutboxRow{project: "tasks", task: []byte(snapshot)})
			if err != nil {
				t.Fatal(err)
			}
			if processed, err := s.ReconcileRouterReviews(ctx, fism.Event{ID: "task.completed", Version: 1, Payload: payload}); processed || err != nil {
				t.Fatalf("reconcile closed task\n Recv: %v, %v\n Want: false, nil", processed, err)
			}
			reviews, err := s.TaskReviewChildren(ctx, "tasks", task.ID)
			want := 1
			if tt.pending {
				want = 0
			}
			if err != nil || len(reviews) != want || (want != 0 && reviews[0].Status != "done") {
				t.Fatalf("reviews after close\n Recv: %#v, %v\n Want: %d retired reviews", reviews, err, want)
			}
		})
	}
}

func TestManagedCompletionWaitsForRemoteResultAndIndependentEvaluation(t *testing.T) {
	for _, reviewEnabled := range []bool{true, false} {
		name := "done request"
		if reviewEnabled {
			name = "review approval"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			s := taskStore(t)
			if err := s.SetPluginEnabled(ctx, "review", reviewEnabled); err != nil {
				t.Fatal(err)
			}
			author := taskActor()
			reviewer := *author
			reviewer.SessionID = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
			reviewer.Provider = "claude"
			task := makeTask(t, s, author)
			if _, err := s.TransitionTask(ctx, "tasks", task.ID, "in_progress", author); err != nil {
				t.Fatal(err)
			}
			binding := TaskCheckoutBinding{Repository: "example.com/project", Remote: "origin", Branch: "amux/" + task.ID, Prefix: "amux/", DefaultBranch: "main", Published: true}
			if _, err := s.db.ExecContext(ctx, "UPDATE projects SET canonical_remote=? WHERE ident='tasks'", binding.Repository); err != nil {
				t.Fatal(err)
			}
			if _, err := s.BindTaskCheckout(ctx, "tasks", task.ID, binding, author); err != nil {
				t.Fatal(err)
			}
			sha := strings.Repeat("a", 40)
			comment, err := s.AddTaskComment(ctx, "tasks", task.ID, author.SessionID, "agent", "Work submitted: "+sha+"\n\nFiles:\n- main.go", nil, author)
			if err != nil {
				t.Fatal(err)
			}
			submitted, err := s.UpdateTaskWorkflow(ctx, "tasks", task.ID, TaskWorkflowUpdate{
				Status: "user_review", ReviewAction: ptr("Review the work"), Changeset: json.RawMessage(`["main.go"]`), SubmissionCommentID: comment.ID,
				Submission: &TaskSubmission{Commit: sha, Remote: "origin", Branch: binding.Branch, Target: "main"},
			}, author)
			if err != nil || submitted.Submission == nil || submitted.Submission.Commit != sha {
				t.Fatalf("submitted: %+v %v", submitted, err)
			}
			done := TaskWorkflowUpdate{Status: "done", Policy: TaskTransitionPolicy{HumanRequest: true}}
			if reviewEnabled {
				reviews, err := s.TaskReviewChildren(ctx, "tasks", task.ID)
				if err != nil || len(reviews) != 1 || reviews[0].CheckoutCommit != sha || reviews[0].CheckoutBaseBranch != binding.Branch {
					t.Fatalf("pinned review: %+v %v", reviews, err)
				}
				if _, err := s.UpdateTaskWorkflow(ctx, "tasks", task.ID, done, nil); !errors.Is(err, ErrTaskConflict) {
					t.Fatalf("ordinary Done bypassed review: %v", err)
				}
				if _, err := s.TransitionTask(ctx, "tasks", reviews[0].ID, "in_progress", &reviewer); err != nil {
					t.Fatal(err)
				}
				if _, err := s.FinishSubmissionReview(ctx, "tasks", reviews[0].ID, "approved", "Checked the submitted commit.", nil, &reviewer); err != nil {
					t.Fatal(err)
				}
			} else if _, err := s.UpdateTaskWorkflow(ctx, "tasks", task.ID, done, nil); err != nil {
				t.Fatal(err)
			}
			pending, err := s.Task(ctx, "tasks", task.ID)
			if err != nil || !pending.Task.MergePending || pending.Task.Status != "todo" {
				t.Fatalf("pending merge: %+v %v", pending, err)
			}
			if _, err := s.TransitionTask(ctx, "tasks", task.ID, "in_progress", author); err != nil {
				t.Fatal(err)
			}
			merge := TaskWorkflowUpdate{MergeResult: &TaskMergeResult{SubmissionCommit: sha, MergedCommit: strings.Repeat("b", 40)}}
			if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER test_fail_evaluation BEFORE INSERT ON task_checkout_commits
 WHEN NEW.commit_sha != '`+sha+`' BEGIN SELECT RAISE(ABORT,'simulated database write failure'); END`); err != nil {
				t.Fatal(err)
			}
			if _, err := s.UpdateTaskWorkflow(ctx, "tasks", task.ID, merge, author); err == nil {
				t.Fatal("failed evaluation write unexpectedly settled the merge")
			}
			stillPending, err := s.Task(ctx, "tasks", task.ID)
			if err != nil || !stillPending.Task.MergePending || stillPending.Task.Status != "in_progress" {
				t.Fatalf("integration was not left retryable: %+v %v", stillPending, err)
			}
			if _, err := s.db.ExecContext(ctx, "DROP TRIGGER test_fail_evaluation"); err != nil {
				t.Fatal(err)
			}
			parked, err := s.UpdateTaskWorkflow(ctx, "tasks", task.ID, merge, author)
			if err != nil || parked.Status != "user_review" || parked.MergePending {
				t.Fatalf("integration did not settle: %+v %v", parked, err)
			}
			parked, err = s.UpdateTaskWorkflow(ctx, "tasks", task.ID, done, nil)
			if err != nil || parked.Status != "user_review" {
				t.Fatalf("ordinary Done bypassed evaluation: %+v %v", parked, err)
			}
			reviews, err := s.TaskReviewChildren(ctx, "tasks", task.ID)
			if err != nil {
				t.Fatal(err)
			}
			var evaluation *Task
			for _, review := range reviews {
				if review.IntegrationEvaluation {
					evaluation = &review
				}
			}
			if evaluation == nil || evaluation.CheckoutCommit != merge.MergeResult.MergedCommit || evaluation.CheckoutBaseBranch != "main" {
				t.Fatalf("expected an evaluation pinned to the merge: %+v", reviews)
			}
			if _, err := s.TransitionTask(ctx, "tasks", evaluation.ID, "in_progress", author); !errors.Is(err, ErrTaskConflict) {
				t.Fatalf("the source contributor could claim independent evaluation: %v", err)
			}
			evaluator := reviewer
			evaluator.SessionID = "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
			if _, err := s.TransitionTask(ctx, "tasks", evaluation.ID, "in_progress", &evaluator); err != nil {
				t.Fatal(err)
			}
			if _, err := s.FinishSubmissionReview(ctx, "tasks", evaluation.ID, "approved", "Verified the combined result.", nil, &evaluator); err != nil {
				t.Fatal(err)
			}
			finished, err := s.Task(ctx, "tasks", task.ID)
			if err != nil || finished.Task.Status != "done" {
				t.Fatalf("task did not finish after independent evaluation: %+v %v", finished, err)
			}
		})
	}
}
