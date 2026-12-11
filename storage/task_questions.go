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
// the full history. Ownership and status are unchanged.
func (s *Store) AskTaskQuestion(ctx context.Context, project, id, question string, options []string, origin *agent.Origin) (*TaskQuestion, error) {
	question, options, err := normalizeTaskQuestion(question, options)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrTaskQuestionInput, err)
	}
	if origin == nil {
		return nil, ErrTaskOwnership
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
		if !IsActiveTaskStatus(t.Status) || t.OwnerOrigin == nil || *t.OwnerOrigin != *actor {
			return ErrTaskOwnership
		}
		encodedOptions, err := json.Marshal(options)
		if err != nil {
			return err
		}
		encodedOrigin, err := json.Marshal(actor)
		if err != nil {
			return err
		}
		// Asking is idempotent while the question is open, so a caller that
		// lost the response to a committed ask gets the same question back.
		open := TaskQuestion{TaskID: id, ProjectIdent: t.ProjectIdent, TaskTitle: t.Title, Question: question, Options: options, Origin: actor}
		err = tx.QueryRowContext(ctx, "SELECT id,comment_id,created_at FROM task_questions WHERE task_id=? AND question=? AND options_json=? AND origin_json=? AND answered_at IS NULL ORDER BY created_at LIMIT 1",
			id, question, string(encodedOptions), string(encodedOrigin)).Scan(&open.ID, &open.CommentID, &open.CreatedAt)
		if err == nil {
			result = &open
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		comment, err := insertTaskComment(ctx, tx, id, actor.SessionID, "agent", taskQuestionComment(question, options), nil, actor)
		if err != nil {
			return err
		}
		questionID, err := uuid.NewV7()
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO task_questions(id,task_id,comment_id,question,options_json,origin_json,created_at) VALUES(?,?,?,?,?,?,?)",
			questionID.String(), id, comment.ID, question, string(encodedOptions), string(encodedOrigin), comment.CreatedAt); err != nil {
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
// newest first. An empty project lists questions across all projectid.
func (s *Store) OpenTaskQuestions(ctx context.Context, project string) ([]TaskQuestion, error) {
	statement := `SELECT q.id,q.task_id,t.project_ident,t.title,q.question,q.options_json,q.comment_id,q.origin_json,q.created_at
 FROM task_questions q JOIN tasks t ON t.id=q.task_id
 WHERE q.answered_at IS NULL AND t.status NOT IN ('done','cancelled')`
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

// WithdrawTaskQuestion closes an open question that the agent session which
// asked it no longer needs answered. A question that is already closed is left
// as it is.
func (s *Store) WithdrawTaskQuestion(ctx context.Context, project, taskID, questionID string, origin *agent.Origin) error {
	if origin == nil {
		return ErrTaskOwnership
	}
	return s.taskMutation(ctx, origin, func(tx *sql.Tx, actor *agent.Origin) error {
		t, err := readTask(ctx, tx, project, taskID)
		if err != nil {
			return err
		}
		if t == nil {
			return ErrTaskNotFound
		}
		_, err = tx.ExecContext(ctx, `UPDATE task_questions SET answered_at=? WHERE id=? AND task_id=? AND answered_at IS NULL
 AND json_extract(origin_json,'$.session_id')=?`, time.Now().UnixMilli(), questionID, taskID, actor.SessionID)
		return err
	})
}
