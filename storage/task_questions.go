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
// open until the user answers it by ID with AnswerTaskQuestion or its task
// leaves the state it was asked in (see closeStrandedTaskQuestions).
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
	// Answer is set when an identical question was already answered for a
	// previous owner, so the asker receives the decision instead of re-asking.
	Answer string `json:"answer,omitempty"`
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
// An identical question that is still open, or that the user already answered
// for a previous owner, is returned instead of being asked again.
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
		if result, err = repeatedTaskQuestion(ctx, tx, t, question, string(encodedOptions), actor); err != nil || result != nil {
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
		encodedOrigin, err := json.Marshal(actor)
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

// taskQuestionForAnswer returns a question's text and whether it is still
// open. A question the state machine already closed still accepts the user's
// answer as a comment; only a second user answer is refused.
func taskQuestionForAnswer(ctx context.Context, q queryer, taskID, questionID string) (string, bool, error) {
	var question, closer string
	var open bool
	err := q.QueryRowContext(ctx, `SELECT q.question,q.answered_at IS NULL,COALESCE((SELECT c.author_type FROM task_comments c WHERE c.id=q.answer_comment_id),'')
 FROM task_questions q WHERE q.id=? AND q.task_id=?`, questionID, taskID).Scan(&question, &open, &closer)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, fmt.Errorf("%w: question does not belong to this task", ErrTaskConflict)
	}
	if err == nil && closer == "user" {
		err = fmt.Errorf("%w: question was already answered", ErrTaskConflict)
	}
	return question, open, err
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

// OpenTaskQuestions lists unanswered questions on active tasks,
// newest first. An empty project lists questions across all projectid.
func (s *Store) OpenTaskQuestions(ctx context.Context, project string) ([]TaskQuestion, error) {
	statement := `SELECT q.id,q.task_id,t.project_ident,t.title,q.question,q.options_json,q.comment_id,q.origin_json,q.created_at
 FROM task_questions q JOIN tasks t ON t.id=q.task_id
 WHERE q.answered_at IS NULL AND t.status IN ('in_progress','stalled')`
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

// repeatedTaskQuestion finds the latest identical question on the task when it
// makes a new one unnecessary: it is still open, the state machine closed it
// unanswered (it reopens for the current owner), or the user already decided it
// (returned with that answer, whoever owned the task then). A generated
// checkout question is the exception: its answer reports a fix, so a block
// that persists afterwards is asked about again.
func repeatedTaskQuestion(ctx context.Context, q queryer, t *Task, question, options string, actor *agent.Origin) (*TaskQuestion, error) {
	prior := TaskQuestion{TaskID: t.ID, ProjectIdent: t.ProjectIdent, TaskTitle: t.Title, Question: question}
	var origin, closer, answer string
	var open bool
	err := q.QueryRowContext(ctx, `SELECT q.id,q.comment_id,COALESCE(q.origin_json,''),q.created_at,q.answered_at IS NULL,COALESCE(c.author_type,''),COALESCE(c.content,'')
 FROM task_questions q LEFT JOIN task_comments c ON c.id=q.answer_comment_id
 WHERE q.task_id=? AND q.question=? AND q.options_json=? ORDER BY q.created_at DESC,q.id DESC LIMIT 1`, t.ID, question, options).
		Scan(&prior.ID, &prior.CommentID, &origin, &prior.CreatedAt, &open, &closer, &answer)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(origin), &prior.Origin)
	_ = json.Unmarshal([]byte(options), &prior.Options)
	switch {
	case open:
	case closer == "system":
		// The state machine closed this question unanswered and the cause still
		// stands, so the same question reopens for the current owner. The close
		// comment stays in the thread; the user is not prompted a second time.
		owner, err := json.Marshal(actor)
		if err != nil {
			return nil, err
		}
		if _, err := insertTaskComment(ctx, q, t.ID, "amux", "system", "Question reopened because the current owner still needs this decision:\n> "+strings.ReplaceAll(question, "\n", "\n> "), nil, nil); err != nil {
			return nil, err
		}
		if _, err := q.ExecContext(ctx, "UPDATE task_questions SET answered_at=NULL,answer_comment_id=NULL,origin_json=? WHERE id=?", string(owner), prior.ID); err != nil {
			return nil, err
		}
		prior.Origin = actor
	case closer == "user" && !prior.IsCheckoutBlockQuestion():
		prior.Answer = answer
	default:
		return nil, nil
	}
	return &prior, nil
}

// closeStrandedTaskQuestions keeps every question with the state it was asked
// in: an active task owned by the asking session. Once a task mutation moves
// the task out of that state, the question is closed with a system comment
// that records the reason, so it cannot strand in the open list.
func closeStrandedTaskQuestions(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `SELECT q.id,q.task_id,q.question,t.status,COALESCE(json_extract(t.owner_origin_json,'$.session_id'),'')
 FROM task_questions q JOIN tasks t ON t.id=q.task_id
 WHERE q.answered_at IS NULL AND (t.status NOT IN ('in_progress','stalled') OR (q.origin_json IS NOT NULL
  AND json_extract(q.origin_json,'$.session_id') IS NOT json_extract(t.owner_origin_json,'$.session_id')))`)
	if err != nil {
		return err
	}
	type stranded struct{ id, task, question, status, owner string }
	var closing []stranded
	for rows.Next() {
		var item stranded
		if err := rows.Scan(&item.id, &item.task, &item.question, &item.status, &item.owner); err != nil {
			rows.Close()
			return err
		}
		closing = append(closing, item)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, item := range closing {
		reason := "changed owner"
		switch {
		case item.status == "user_review":
			reason = "was sent to user review"
		case item.status == "done":
			reason = "is done"
		case item.status == "cancelled":
			reason = "was cancelled"
		case item.owner == "":
			reason = "returned to the queue"
		}
		note, err := insertTaskComment(ctx, tx, item.task, "amux", "system",
			"Question closed without an answer because the task "+reason+":\n> "+strings.ReplaceAll(item.question, "\n", "\n> "), nil, nil)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE task_questions SET answered_at=?,answer_comment_id=? WHERE id=? AND answered_at IS NULL", note.CreatedAt, note.ID, item.id); err != nil {
			return err
		}
	}
	return nil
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
