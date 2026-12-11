package storage

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nitecon/amux/identity/agent"
)

// A question belongs to the state it was asked in: an active task under the
// asking owner. Every transition out of that state closes it with the reason.
func TestQuestionClosesWhenTaskLeavesAskedState(t *testing.T) {
	now := time.UnixMilli(1_800_000_000_000)
	action := "Decide the release"
	for name, tc := range map[string]struct {
		leave  func(*testing.T, *Store, *Task) (*Task, error)
		reason string
	}{
		"released": {func(t *testing.T, s *Store, task *Task) (*Task, error) {
			return s.TransitionTask(context.Background(), "tasks", task.ID, "todo", taskActor())
		}, "returned to the queue"},
		"user review": {func(t *testing.T, s *Store, task *Task) (*Task, error) {
			return s.UpdateTaskWorkflow(context.Background(), "tasks", task.ID, TaskWorkflowUpdate{Status: "user_review", ReviewAction: &action, Changeset: json.RawMessage(`null`)}, taskActor())
		}, "sent to user review"},
		"done": {func(t *testing.T, s *Store, task *Task) (*Task, error) {
			return s.UpdateTaskWorkflow(context.Background(), "tasks", task.ID, TaskWorkflowUpdate{Status: "done", Changeset: json.RawMessage(`null`), Policy: TaskTransitionPolicy{HumanRequest: true}}, nil)
		}, "is done"},
		"cancelled": {func(t *testing.T, s *Store, task *Task) (*Task, error) {
			_, err := s.CancelTask(context.Background(), "tasks", task.ID, "No longer needed", json.RawMessage(`null`), taskActor())
			return nil, err
		}, "was cancelled"},
		"reassigned": {func(t *testing.T, s *Store, task *Task) (*Task, error) {
			target := *taskActor()
			target.SessionID, target.InstanceID = "cccccccc-cccc-4ccc-8ccc-cccccccccccc", "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
			registered, err := s.RegisterTarget(context.Background(), "tasks", TargetRegistration{Origin: target, Generation: "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"}, now)
			if err != nil {
				return nil, err
			}
			return s.ReassignTask(context.Background(), "tasks", task.ID, *taskActor(), registered.Target, now)
		}, "changed owner"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			s := taskStore(t)
			if _, err := s.db.ExecContext(ctx, "UPDATE projects SET kind='adhoc' WHERE ident='tasks'"); err != nil {
				t.Fatal(err)
			}
			task := makeTask(t, s, taskActor())
			if _, err := s.TransitionTask(ctx, "tasks", task.ID, "in_progress", taskActor()); err != nil {
				t.Fatal(err)
			}
			question, err := s.AskTaskQuestion(ctx, "tasks", task.ID, "Which branch?", nil, taskActor())
			if err != nil {
				t.Fatal(err)
			}
			left, err := tc.leave(t, s, task)
			if err != nil {
				t.Fatal(err)
			}
			if left != nil && left.WaitingOnUser {
				t.Fatalf("transition result still reports waiting on the user: %+v", left)
			}
			if open, err := s.OpenTaskQuestions(ctx, ""); err != nil || len(open) != 0 {
				t.Fatalf("question stayed open: %+v, %v", open, err)
			}
			detail, err := s.Task(ctx, "tasks", task.ID)
			if err != nil || detail.Task.WaitingOnUser {
				t.Fatalf("task still waiting on the user: %+v, %v", detail, err)
			}
			var note, author string
			if err := s.db.QueryRowContext(ctx, `SELECT c.content,c.author_type FROM task_questions q JOIN task_comments c ON c.id=q.answer_comment_id
 WHERE q.id=? AND q.answered_at IS NOT NULL`, question.ID).Scan(&note, &author); err != nil {
				t.Fatalf("closed question has no retained reason: %v", err)
			}
			if author != "system" || !strings.Contains(note, tc.reason) || !strings.Contains(note, "Which branch?") {
				t.Fatalf("close reason = %s %q", author, note)
			}
			// A late answer from a stale inbox card is kept as a comment, not refused.
			late, err := s.AnswerTaskQuestion(ctx, "tasks", task.ID, question.ID, "Use main")
			if err != nil || !strings.Contains(late.Content, "Use main") {
				t.Fatalf("late answer = %+v, %v", late, err)
			}
			if after, err := s.Task(ctx, "tasks", task.ID); err != nil || after.Task.Status != detail.Task.Status {
				t.Fatalf("late answer moved the task: %+v, %v", after, err)
			}
		})
	}
}

func TestOpenQuestionStaysAnswerableWhileTaskWaits(t *testing.T) {
	ctx := context.Background()
	s := taskStore(t)
	task := makeTask(t, s, taskActor())
	if _, err := s.TransitionTask(ctx, "tasks", task.ID, "in_progress", taskActor()); err != nil {
		t.Fatal(err)
	}
	question, err := s.AskTaskQuestion(ctx, "tasks", task.ID, "Which branch?", nil, taskActor())
	if err != nil {
		t.Fatal(err)
	}
	// Stalling and instance rotation keep the same owner in the same state.
	if _, err := s.db.ExecContext(ctx, "UPDATE tasks SET status='stalled' WHERE id=?", task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddTaskComment(ctx, "tasks", task.ID, "user", "user", "Unrelated note", nil, nil); err != nil {
		t.Fatal(err)
	}
	if open, err := s.OpenTaskQuestions(ctx, ""); err != nil || len(open) != 1 {
		t.Fatalf("question closed while its task still waits: %+v, %v", open, err)
	}
	if _, err := s.AnswerTaskQuestion(ctx, "tasks", task.ID, question.ID, "Use main"); err != nil {
		t.Fatalf("open question refused its answer: %v", err)
	}
}

func TestSameQuestionIsNotAskedTwice(t *testing.T) {
	ctx := context.Background()
	now := time.UnixMilli(1_800_000_000_000)
	s, task, actor, target := reassignmentFixture(t, nil, now)
	if _, err := s.TransitionTask(ctx, "tasks", task.ID, "in_progress", &actor); err != nil {
		t.Fatal(err)
	}
	first, err := s.AskTaskQuestion(ctx, "tasks", task.ID, "Which branch?", []string{"main", "dev"}, &actor)
	if err != nil {
		t.Fatal(err)
	}
	again, err := s.AskTaskQuestion(ctx, "tasks", task.ID, " Which branch? ", []string{"main", "dev"}, &actor)
	if err != nil || again.ID != first.ID || again.Answer != "" {
		t.Fatalf("open question was asked again: %+v, %v", again, err)
	}
	if _, err := s.AnswerTaskQuestion(ctx, "tasks", task.ID, first.ID, "main"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReassignTask(ctx, "tasks", task.ID, actor, target, now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TransitionTask(ctx, "tasks", task.ID, "in_progress", &target.Origin); err != nil {
		t.Fatal(err)
	}
	inherited, err := s.AskTaskQuestion(ctx, "tasks", task.ID, "Which branch?", []string{"main", "dev"}, &target.Origin)
	if err != nil || inherited.ID != first.ID || !strings.HasSuffix(inherited.Answer, "main") {
		t.Fatalf("new owner re-asked an answered question: %+v, %v", inherited, err)
	}
	if open, err := s.OpenTaskQuestions(ctx, ""); err != nil || len(open) != 0 {
		t.Fatalf("open questions = %+v, %v", open, err)
	}
	var asked int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM task_questions WHERE task_id=?", task.ID).Scan(&asked); err != nil || asked != 1 {
		t.Fatalf("question rows = %d, %v", asked, err)
	}
}

// A question the state machine closed unanswered is the same unresolved cause
// for the next owner: it reopens instead of prompting the user a second time.
func TestUnansweredQuestionReopensForNewOwner(t *testing.T) {
	ctx := context.Background()
	now := time.UnixMilli(1_800_000_000_000)
	s, task, actor, target := reassignmentFixture(t, nil, now)
	if _, err := s.TransitionTask(ctx, "tasks", task.ID, "in_progress", &actor); err != nil {
		t.Fatal(err)
	}
	first, err := s.AskTaskQuestion(ctx, "tasks", task.ID, "Which branch?", []string{"main", "dev"}, &actor)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReassignTask(ctx, "tasks", task.ID, actor, target, now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TransitionTask(ctx, "tasks", task.ID, "in_progress", &target.Origin); err != nil {
		t.Fatal(err)
	}
	if open, err := s.OpenTaskQuestions(ctx, ""); err != nil || len(open) != 0 {
		t.Fatalf("question stayed open across reassignment: %+v, %v", open, err)
	}
	again, err := s.AskTaskQuestion(ctx, "tasks", task.ID, "Which branch?", []string{"main", "dev"}, &target.Origin)
	if err != nil || again.ID != first.ID || again.Answer != "" {
		t.Fatalf("unresolved cause was asked as a new question: %+v, %v", again, err)
	}
	open, err := s.OpenTaskQuestions(ctx, "")
	if err != nil || len(open) != 1 || open[0].ID != first.ID || open[0].Origin == nil || *open[0].Origin != target.Origin {
		t.Fatalf("reopened question = %+v, %v", open, err)
	}
	var asked, prompts, closures int
	if err := s.db.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM task_questions WHERE task_id=?1),
 (SELECT COUNT(*) FROM task_comments WHERE task_id=?1 AND content LIKE 'Question for the user:%'),
 (SELECT COUNT(*) FROM task_comments WHERE task_id=?1 AND content LIKE 'Question closed without an answer because the task changed owner%')`, task.ID).Scan(&asked, &prompts, &closures); err != nil {
		t.Fatal(err)
	}
	if asked != 1 || prompts != 1 || closures != 1 {
		t.Fatalf("question rows=%d prompts=%d retained closures=%d", asked, prompts, closures)
	}
	if _, err := s.AnswerTaskQuestion(ctx, "tasks", task.ID, first.ID, "main"); err != nil {
		t.Fatalf("reopened question refused its answer: %v", err)
	}
}

// A decision given after the state machine closed a question is recorded
// against that question: it is not accepted twice, it does not move the task,
// and the next asker receives it.
func TestLateAnswerIsRecordedAsTheDecision(t *testing.T) {
	for name, next := range map[string]func(RegisteredTargetIdentity) *agent.Origin{
		"same session": func(RegisteredTargetIdentity) *agent.Origin { return taskActor() },
		"new owner":    func(target RegisteredTargetIdentity) *agent.Origin { return &target.Origin },
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			s, task, actor, target := reassignmentFixture(t, nil, time.UnixMilli(1_800_000_000_000))
			if _, err := s.TransitionTask(ctx, "tasks", task.ID, "in_progress", &actor); err != nil {
				t.Fatal(err)
			}
			question, err := s.AskTaskQuestion(ctx, "tasks", task.ID, "Which branch?", nil, &actor)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.TransitionTask(ctx, "tasks", task.ID, "todo", &actor); err != nil {
				t.Fatal(err)
			}
			if _, err := s.AnswerTaskQuestion(ctx, "tasks", task.ID, question.ID, "main"); err != nil {
				t.Fatal(err)
			}
			if _, err := s.AnswerTaskQuestion(ctx, "tasks", task.ID, question.ID, "dev"); !errors.Is(err, ErrTaskConflict) {
				t.Fatalf("second late answer: %v", err)
			}
			detail, err := s.Task(ctx, "tasks", task.ID)
			if err != nil || detail.Task.Status != "todo" || detail.Task.WaitingOnUser {
				t.Fatalf("late answer changed the task: %+v, %v", detail, err)
			}
			closures := 0
			for _, comment := range detail.Comments {
				if comment.AuthorType == "system" && strings.Contains(comment.Content, "Question closed without an answer because the task returned to the queue") {
					closures++
				}
			}
			if closures != 1 {
				t.Fatalf("close reason not retained: %+v", detail.Comments)
			}
			owner := next(target)
			if _, err := s.TransitionTask(ctx, "tasks", task.ID, "in_progress", owner); err != nil {
				t.Fatal(err)
			}
			decided, err := s.AskTaskQuestion(ctx, "tasks", task.ID, "Which branch?", nil, owner)
			if err != nil || decided.ID != question.ID || !strings.HasSuffix(decided.Answer, "main") {
				t.Fatalf("next asker did not receive the late decision: %+v, %v", decided, err)
			}
			if open, err := s.OpenTaskQuestions(ctx, ""); err != nil || len(open) != 0 {
				t.Fatalf("open questions = %+v, %v", open, err)
			}
		})
	}
}
