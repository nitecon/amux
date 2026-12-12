package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/conversation"
	"github.com/nitecon/amux/identity/agent"
	projectid "github.com/nitecon/amux/identity/project"
)

const (
	maxTaskQuestionBytes = 8192
	maxTaskQuestionOpts  = 8
	maxTaskQuestionOpt   = 200
)

// ErrTaskQuestionInput reports an invalid question or option list.
var ErrTaskQuestionInput = errors.New("invalid task question")

// TaskQuestion is a decision an owning agent needs from the user. It stays
// open until the user answers it by ID with AnswerTaskQuestion.
type TaskQuestion struct {
	ID           string        `json:"id"`
	TaskID       string        `json:"task_id"`
	ProjectIdent string        `json:"project_ident"`
	TaskTitle    string        `json:"task_title"`
	Question     string        `json:"question"`
	Options      []string      `json:"options"`
	CommentID    string        `json:"comment_id"`
	Origin       *agent.Origin `json:"origin"`
	CreatedAt    int64         `json:"created_at"`
}

func normalizeTaskQuestion(question string, options []string) (string, []string, error) {
	question = strings.TrimSpace(question)
	if question == "" || len(question) > maxTaskQuestionBytes {
		return "", nil, fmt.Errorf("question must be non-empty and at most %d bytes", maxTaskQuestionBytes)
	}
	if len(options) > maxTaskQuestionOpts {
		return "", nil, fmt.Errorf("at most %d options are allowed", maxTaskQuestionOpts)
	}
	clean := make([]string, 0, len(options))
	for _, option := range options {
		option = strings.TrimSpace(option)
		if option == "" || len(option) > maxTaskQuestionOpt || strings.ContainsAny(option, "\r\n") {
			return "", nil, fmt.Errorf("each option must be a single non-empty line of at most %d bytes", maxTaskQuestionOpt)
		}
		clean = append(clean, option)
	}
	return question, clean, nil
}

func taskQuestionComment(question string, options []string) string {
	var body strings.Builder
	body.WriteString("Question for the user:\n\n" + question)
	if len(options) > 0 {
		body.WriteString("\n\nSuggested answers:")
		for i, option := range options {
			fmt.Fprintf(&body, "\n%d. %s", i+1, option)
		}
	}
	return body.String()
}

const checkoutQuestionPrefix = "I cannot start work because the checkout is blocked. "
const checkoutQuestionSuffix = ". Can you resolve this checkout issue?"

// CheckoutBlockQuestion identifies the question generated for a checkout block.
func CheckoutBlockQuestion(reason string) string {
	return checkoutQuestionPrefix + strings.TrimSpace(reason) + checkoutQuestionSuffix
}

func (q TaskQuestion) IsCheckoutBlockQuestion() bool {
	return q.Origin != nil && len(q.Options) == 0 && len(q.Question) > len(checkoutQuestionPrefix)+len(checkoutQuestionSuffix) &&
		strings.HasPrefix(q.Question, checkoutQuestionPrefix) && strings.HasSuffix(q.Question, checkoutQuestionSuffix)
}

// AskTaskQuestion records an open question from the active owner of a task.
// The question is also posted as an agent comment so the task thread keeps
// the full history. Ownership and status are unchanged. Without an origin it
// records an Amux housekeeping question, which is accepted only on a closed
// task so it never marks running work as waiting on the user.
func (s *Store) AskTaskQuestion(ctx context.Context, project, id, question string, options []string, origin *agent.Origin) (*TaskQuestion, error) {
	question, options, err := normalizeTaskQuestion(question, options)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrTaskQuestionInput, err)
	}
	var result *TaskQuestion
	err = s.taskMutation(ctx, origin, func(tx *sql.Tx, actor *agent.Origin) error {
		t, err := readTask(ctx, tx, project, id)
		if err != nil {
			return err
		}
		if t == nil {
			return ErrTaskNotFound
		}
		author, authorType := "amux", "system"
		if actor == nil {
			if t.Status != "done" && t.Status != "cancelled" {
				return ErrTaskOwnership
			}
		} else if !IsActiveTaskStatus(t.Status) || t.OwnerOrigin == nil || *t.OwnerOrigin != *actor {
			return ErrTaskOwnership
		} else {
			author, authorType = actor.SessionID, "agent"
		}
		comment, err := insertTaskComment(ctx, tx, id, author, authorType, taskQuestionComment(question, options), nil, actor)
		if err != nil {
			return err
		}
		questionID, err := uuid.NewV7()
		if err != nil {
			return err
		}
		encodedOptions, err := json.Marshal(options)
		if err != nil {
			return err
		}
		var encodedOrigin any
		if actor != nil {
			raw, err := json.Marshal(actor)
			if err != nil {
				return err
			}
			encodedOrigin = string(raw)
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO task_questions(id,task_id,comment_id,question,options_json,origin_json,created_at) VALUES(?,?,?,?,?,?,?)",
			questionID.String(), id, comment.ID, question, string(encodedOptions), encodedOrigin, comment.CreatedAt); err != nil {
			return err
		}
		result = &TaskQuestion{ID: questionID.String(), TaskID: id, ProjectIdent: t.ProjectIdent, TaskTitle: t.Title, Question: question, Options: options, CommentID: comment.ID, Origin: actor, CreatedAt: comment.CreatedAt}
		return nil
	})
	return result, err
}

// TaskAnswerComment labels a user answer with the question it answers, so the
// task thread and the owner notification identify the decision.
func TaskAnswerComment(question, answer string) string {
	return "Answer to question:\n> " + strings.ReplaceAll(question, "\n", "\n> ") + "\n\n" + answer
}

// openTaskQuestionText returns the text of an open question on a task.
func openTaskQuestionText(ctx context.Context, q queryer, taskID, questionID string) (string, error) {
	var question string
	err := q.QueryRowContext(ctx, "SELECT question FROM task_questions WHERE id=? AND task_id=? AND answered_at IS NULL", questionID, taskID).Scan(&question)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("%w: question is not open on this task", ErrTaskConflict)
	}
	return question, err
}

// answerTaskQuestion closes one open question on a task with the given user
// comment.
func answerTaskQuestion(ctx context.Context, q queryer, taskID, questionID, commentID string, at int64) error {
	result, err := q.ExecContext(ctx, "UPDATE task_questions SET answered_at=?,answer_comment_id=? WHERE id=? AND task_id=? AND answered_at IS NULL", at, commentID, questionID, taskID)
	if err != nil {
		return err
	}
	if count, err := result.RowsAffected(); err != nil {
		return err
	} else if count == 0 {
		return fmt.Errorf("%w: question is not open on this task", ErrTaskConflict)
	}
	return nil
}

// OpenTaskQuestions lists unanswered questions on tasks that are not finished,
// and unanswered Amux housekeeping questions on closed tasks, newest first.
// An empty project lists questions across all projectid.
func (s *Store) OpenTaskQuestions(ctx context.Context, project string) ([]TaskQuestion, error) {
	statement := `SELECT q.id,q.task_id,t.project_ident,t.title,q.question,q.options_json,q.comment_id,q.origin_json,q.created_at
 FROM task_questions q JOIN tasks t ON t.id=q.task_id
 WHERE q.answered_at IS NULL AND (t.status NOT IN ('done','cancelled') OR q.origin_json IS NULL)`
	var params []any
	if project != "" {
		statement += " AND t.project_ident=?"
		params = append(params, projectid.NormalizeIdent(project))
	}
	rows, err := s.db.QueryContext(ctx, statement+" ORDER BY q.created_at DESC,q.id DESC", params...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []TaskQuestion{}
	for rows.Next() {
		var question TaskQuestion
		var options string
		var origin *string
		if err := rows.Scan(&question.ID, &question.TaskID, &question.ProjectIdent, &question.TaskTitle, &question.Question, &options, &question.CommentID, &origin, &question.CreatedAt); err != nil {
			return nil, err
		}
		if json.Unmarshal([]byte(options), &question.Options) != nil || question.Options == nil {
			question.Options = []string{}
		}
		if origin != nil {
			_ = json.Unmarshal([]byte(*origin), &question.Origin)
		}
		result = append(result, question)
	}
	return result, rows.Err()
}

// queueAnsweredTask wakes the saved pool conversation even if the slot has
// rotated its instance while running another task. The comment ID is the
// durable prompt identity used by notification delivery and timed recovery.
func queueAnsweredTask(ctx context.Context, tx *sql.Tx, task *Task, answer *TaskComment) error {
	var ready bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM amux_thread_runs r
 JOIN amux_threads c ON c.id=r.conversation_id JOIN tasks t ON t.id=r.task_id
 WHERE t.id=? AND t.owner_origin_json=c.owner_json AND t.status IN ('in_progress','stalled')
 AND NOT EXISTS(SELECT 1 FROM thread_revoked v WHERE v.conversation_id=c.id)
 AND NOT EXISTS(SELECT 1 FROM task_questions q WHERE q.task_id=t.id AND q.answered_at IS NULL))`, task.ID).Scan(&ready)
	if err != nil || !ready {
		return err
	}
	_, err = enqueueConversationCommandIn(ctx, tx, task.ProjectIdent, task.ID, answer.ID, conversation.Command{Kind: "prompt", Text: answer.Content})
	return err
}

func resolveCheckoutQuestions(ctx context.Context, tx *sql.Tx, id string) (sql.Result, error) {
	return tx.ExecContext(ctx, `UPDATE task_questions SET answered_at=?
 WHERE task_id=? AND answered_at IS NULL AND origin_json IS NOT NULL AND json_array_length(options_json)=0
 AND question GLOB ?`, time.Now().UnixMilli(), id, checkoutQuestionPrefix+"?*"+checkoutQuestionSuffix)
}

// ResolveHousekeepingQuestion closes one unanswered Amux housekeeping question
// whose subject no longer exists, such as a cleanup question about a removed
// worktree. Only an originless question on the given task is affected, and a
// question that is already closed is left unchanged.
func (s *Store) ResolveHousekeepingQuestion(ctx context.Context, project, taskID, questionID string) error {
	return s.taskMutation(ctx, nil, func(tx *sql.Tx, _ *agent.Origin) error {
		t, err := readTask(ctx, tx, project, taskID)
		if err != nil {
			return err
		}
		if t == nil {
			return ErrTaskNotFound
		}
		var open bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM task_questions WHERE id=? AND task_id=? AND origin_json IS NULL AND answered_at IS NULL)", questionID, taskID).Scan(&open); err != nil || !open {
			return err
		}
		comment, err := insertTaskComment(ctx, tx, taskID, "amux", "system", "Amux removed the worktree this question was about, so it no longer needs an answer.", nil, nil)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "UPDATE task_questions SET answered_at=?,answer_comment_id=? WHERE id=? AND task_id=? AND origin_json IS NULL AND answered_at IS NULL", comment.CreatedAt, comment.ID, questionID, taskID)
		return err
	})
}
