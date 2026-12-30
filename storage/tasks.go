package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/tasks/platform"
	"github.com/nitecon/amux/worker/conversation"
	"github.com/nitecon/amux/worker/identity/agent"
)

var (
	ErrTaskOwnership   = errors.New("task ownership requires the exact claiming agent session and instance")
	ErrTaskNotFound    = errors.New("task not found")
	ErrTaskConflict    = errors.New("task state conflict")
	ErrTaskUnsupported = errors.New("task workflow is not yet ported")
	ErrTaskChangeset   = errors.New("task transition requires an explicit file-change declaration; the task has not moved")
)

// IsActiveTaskStatus reports whether status represents active work with a retained claim.
func IsActiveTaskStatus(status string) bool {
	return status == "in_progress" || status == "stalled"
}

// IsReorderableTaskStatus reports whether status is a board column whose tasks can be reordered.
func IsReorderableTaskStatus(status string) bool {
	return status == "todo" || IsActiveTaskStatus(status) || status == "user_review" || status == "done"
}

// IsValidTaskStatus reports whether status is a known task status.
func IsValidTaskStatus(status string) bool {
	return IsReorderableTaskStatus(status) || status == "cancelled"
}

// OpenTaskStatuses returns the statuses listed when no status filter is given.
func OpenTaskStatuses() []string {
	return []string{"todo", "in_progress", "stalled"}
}

type TaskParent struct {
	ID           string `json:"id"`
	ProjectIdent string `json:"project_ident"`
	Title        string `json:"title"`
}
type Task struct {
	Handoff                   *TaskHandoffReceipt `json:"handoff,omitempty"`
	Revision                  int64               `json:"revision"`
	CheckoutBlock             *string             `json:"checkout_block,omitempty"`
	Changeset                 []string            `json:"changeset"`
	TaskType                  string              `json:"-"`
	Parent                    *TaskParent         `json:"parent"`
	Routing                   json.RawMessage     `json:"routing"`
	Requester                 json.RawMessage     `json:"requester"`
	ID                        string              `json:"id"`
	ProjectIdent              string              `json:"project_ident"`
	Title                     string              `json:"title"`
	Goal                      *string             `json:"goal"`
	Description               *string             `json:"description"`
	ReviewAction              *string             `json:"review_action"`
	Details                   *string             `json:"details"`
	Status                    string              `json:"status"`
	Rank                      int64               `json:"rank"`
	Labels                    []string            `json:"labels"`
	Hostname                  *string             `json:"hostname"`
	OwnerAgentID              *string             `json:"owner_agent_id"`
	OwnerOrigin               *agent.Origin       `json:"owner_origin"`
	CompletionOwner           *agent.Origin       `json:"completion_owner"`
	CheckoutCommit            string              `json:"checkout_commit,omitempty"`
	CheckoutBaseBranch        string              `json:"checkout_base_branch,omitempty"`
	Reporter                  string              `json:"reporter"`
	CreatedAt                 int64               `json:"created_at"`
	UpdatedAt                 int64               `json:"updated_at"`
	StartedAt                 *int64              `json:"started_at"`
	DoneAt                    *int64              `json:"done_at"`
	Kind                      string              `json:"kind"`
	DelegatedToProjectIdent   *string             `json:"delegated_to_project_ident"`
	DelegatedFromProjectIdent *string             `json:"delegated_from_project_ident"`
	DelegatedFromTaskID       *string             `json:"delegated_from_task_id"`
	DelegatedToTaskID         *string             `json:"delegated_to_task_id"`
	DelegationReady           bool                `json:"delegation_ready"`
	// WaitingOnUser reports an unanswered task_ask question; ownership is unchanged.
	WaitingOnUser bool `json:"waiting_on_user"`
	// QueueReason says what a queued task waits on. It is set when a task is read.
	QueueReason string `json:"queue_reason,omitempty"`
}
type TaskComment struct {
	Attribution *agent.Attribution `json:"attribution,omitempty"`
	ID          string             `json:"id"`
	TaskID      string             `json:"task_id"`
	Author      string             `json:"author"`
	AuthorType  string             `json:"author_type"`
	Content     string             `json:"content"`
	CreatedAt   int64              `json:"created_at"`
	Hostname    *string            `json:"hostname"`
	Origin      *agent.Origin      `json:"origin"`
}
type TaskDetail struct {
	Task         Task          `json:"task"`
	Comments     []TaskComment `json:"comments"`
	CommentCount int64         `json:"-"`
}
type TaskInsert struct {
	Project, Title, Reporter                                   string
	Description, Details, Hostname, Goal, ParentID, RootReason *string
	CanonicalRemote                                            *string
	Labels                                                     []string
	Requester                                                  *RegisteredTargetIdentity
	Routing                                                    *TaskRouting
}

func NormalizeTaskGoal(goal *string) (*string, error) {
	if goal == nil {
		return nil, nil
	}
	clean := strings.TrimSpace(*goal)
	if clean == "" {
		return nil, nil
	}
	if len(clean) > 128 || strings.IndexFunc(clean, unicode.IsControl) >= 0 {
		return nil, fmt.Errorf("goal must be at most 128 UTF-8 bytes with no control characters")
	}
	return &clean, nil
}

func (s *Store) taskMutation(ctx context.Context, origin *agent.Origin, mutate func(*sql.Tx, *agent.Origin) error) error {
	origin, err := agent.NormalizeOrigin(origin)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := validateConversationOwner(ctx, tx, origin); err != nil {
		return err
	}
	var raw any
	if origin != nil {
		if _, err := readActionAttribution(ctx, tx, *origin); err != nil {
			return err
		}
		b, err := json.Marshal(origin)
		if err != nil {
			return err
		}
		raw = string(b)
	}
	if _, err := tx.ExecContext(ctx, "UPDATE task_mutation_context SET origin_json=? WHERE id=1", raw); err != nil {
		return err
	}
	if err := mutate(tx, origin); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE task_mutation_context SET origin_json=NULL WHERE id=1"); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.wakeTaskEvents()
	return nil
}

const taskSelect = `t.id,t.project_ident,t.title,t.description,t.details,t.status,t.rank,t.labels,t.hostname,t.owner_agent_id,t.reporter,t.created_at,t.updated_at,t.started_at,t.done_at,t.kind,t.delegated_to_project_ident,t.delegated_to_task_id,t.owner_origin_json,t.goal,t.routing_json,t.requester_json,
 COALESCE((SELECT revision FROM task_revisions WHERE task_id=t.id),0),
 (SELECT reason FROM task_checkout_blocks b WHERE b.task_id=t.id AND b.owner_json=t.owner_origin_json),
 (SELECT json_object('id',p.id,'project_ident',p.project_ident,'title',p.title) FROM task_subtasks s JOIN tasks p ON p.id=s.parent_id WHERE s.child_id=t.id),t.review_action,t.task_type,t.changeset_json,
 (SELECT origin_json FROM task_completion_owners WHERE task_id=t.id),
 (t.kind='delegated' AND EXISTS(SELECT 1 FROM task_delegations d JOIN tasks target ON target.id=d.target_task_id AND target.project_ident=d.target_project_ident WHERE d.source_project_ident=t.project_ident AND d.source_task_id=t.id AND target.status='done')),
 (t.status NOT IN ('done','cancelled') AND EXISTS(SELECT 1 FROM task_questions q WHERE q.task_id=t.id AND q.answered_at IS NULL)),
 (SELECT json_object('operation_id',h.operation_id,'previous',json(h.previous_json),'published_commit',h.published_commit,
 'instructions',h.instructions,'forced',json(CASE WHEN h.forced=1 THEN 'true' ELSE 'false' END))
 FROM task_handoffs h WHERE h.task_id=t.id ORDER BY h.created_at DESC,h.rowid DESC LIMIT 1),
 COALESCE((SELECT commit_sha FROM task_checkout_commits WHERE task_id=t.id),''),
 COALESCE((SELECT branch FROM task_checkout_commits WHERE task_id=t.id),''),
 (SELECT source_project_ident FROM task_delegations d WHERE d.target_project_ident=t.project_ident AND d.target_task_id=t.id),
 (SELECT source_task_id FROM task_delegations d WHERE d.target_project_ident=t.project_ident AND d.target_task_id=t.id)`

func scanTask(row scanner) (*Task, error) {
	var t Task
	var labels, origin, routing, requester, parent, changeset, completion, handoff *string
	err := row.Scan(&t.ID, &t.ProjectIdent, &t.Title, &t.Description, &t.Details, &t.Status, &t.Rank, &labels, &t.Hostname, &t.OwnerAgentID, &t.Reporter, &t.CreatedAt, &t.UpdatedAt, &t.StartedAt, &t.DoneAt, &t.Kind, &t.DelegatedToProjectIdent, &t.DelegatedToTaskID, &origin, &t.Goal, &routing, &requester, &t.Revision, &t.CheckoutBlock, &parent, &t.ReviewAction, &t.TaskType, &changeset, &completion, &t.DelegationReady, &t.WaitingOnUser, &handoff, &t.CheckoutCommit, &t.CheckoutBaseBranch, &t.DelegatedFromProjectIdent, &t.DelegatedFromTaskID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	t.Labels = []string{}
	if labels != nil {
		if err := json.Unmarshal([]byte(*labels), &t.Labels); err != nil {
			t.Labels = []string{}
		}
	}
	if t.Labels == nil {
		t.Labels = []string{}
	}
	for _, field := range []struct {
		raw   *string
		value any
	}{{origin, &t.OwnerOrigin}, {parent, &t.Parent}, {completion, &t.CompletionOwner}, {changeset, &t.Changeset}, {handoff, &t.Handoff}} {
		if field.raw != nil {
			if err := json.Unmarshal([]byte(*field.raw), field.value); err != nil {
				return nil, err
			}
		}
	}
	if routing == nil || !json.Valid([]byte(*routing)) {
		return nil, fmt.Errorf("invalid task routing")
	}
	t.Routing = json.RawMessage(*routing)
	if requester != nil {
		if !json.Valid([]byte(*requester)) {
			return nil, fmt.Errorf("invalid task requester")
		}
		t.Requester = json.RawMessage(*requester)
	}
	return &t, nil
}
func readTask(ctx context.Context, q queryer, project, id string) (*Task, error) {
	return scanTask(q.QueryRowContext(ctx, "SELECT "+taskSelect+" FROM tasks t WHERE t.id=? AND t.project_ident=?", id, projectid.NormalizeIdent(project)))
}

func (s *Store) InsertTask(ctx context.Context, input TaskInsert, origin *agent.Origin) (*Task, error) {
	if input.Requester != nil {
		normalized, err := agent.NormalizeOrigin(&input.Requester.Origin)
		if err != nil {
			return nil, fmt.Errorf("%w: invalid requester origin", ErrTaskDelegation)
		}
		requester := *input.Requester
		requester.Origin = *normalized
		input.Requester = &requester
	}
	var result *Task
	err := s.taskMutation(ctx, origin, func(tx *sql.Tx, actor *agent.Origin) error {
		var err error
		result, err = insertTaskRecord(ctx, tx, input, actor, "general")
		return err
	})
	return result, err
}

func insertTaskRecord(ctx context.Context, tx *sql.Tx, input TaskInsert, actor *agent.Origin, taskType string) (*Task, error) {

	input.Project = projectid.NormalizeIdent(input.Project)
	if err := requireEnrolledTaskExecution(ctx, tx, input.Project, actor); err != nil {
		return nil, err
	}
	if strings.TrimSpace(input.Title) == "" {
		return nil, fmt.Errorf("title must be non-empty")
	}
	requiredOS, err := platform.RequiredOS(input.Labels)
	if err != nil {
		return nil, err
	}
	goal, err := NormalizeTaskGoal(input.Goal)
	if err != nil {
		return nil, err
	}
	if input.RootReason != nil {
		if (*input.RootReason != "user-directed" && *input.RootReason != "principle") || input.ParentID != nil || input.Details == nil || strings.TrimSpace(*input.Details) == "" || hasLabel(input.Labels, "autoreview-finding") {
			return nil, fmt.Errorf("root_reason requires an explanatory specification and cannot accompany a parent or review finding")
		}
	}
	p, err := getProject(ctx, tx, input.Project)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, ErrTaskNotFound
	}
	routingJSON, routedOwner, err := taskCreationRouting(ctx, tx, p, input.CanonicalRemote, requiredOS, input.Routing, actor)
	if err != nil {
		return nil, err
	}
	var requesterJSON any
	if input.Requester != nil {
		if err := validateTaskRequester(ctx, tx, input.Project, input.Labels, input.Requester, actor); err != nil {
			return nil, err
		}
		encoded, err := json.Marshal(input.Requester)
		if err != nil {
			return nil, err
		}
		requesterJSON = string(encoded)
	}
	var parent *Task
	if input.ParentID != nil {
		parent, err = readTask(ctx, tx, input.Project, *input.ParentID)
		if err != nil {
			return nil, err
		}
		if parent == nil {
			return nil, fmt.Errorf("parent %w", ErrTaskNotFound)
		}
	}
	var ownerID, ownerJSON any
	if routedOwner != nil {
		ownerID = routedOwner.SessionID
		encoded, err := json.Marshal(routedOwner)
		if err != nil {
			return nil, err
		}
		ownerJSON = string(encoded)
	}
	id, err := persistTaskRow(ctx, tx, input, taskType, goal, string(routingJSON), ownerID, ownerJSON, requesterJSON)
	if err != nil {
		return nil, err
	}
	if parent != nil {
		if err := attachTaskParent(ctx, tx, parent, id); err != nil {
			return nil, err
		}
	}
	if input.RootReason != nil {
		authorType := "user"
		if actor != nil {
			authorType = "agent"
		}
		if _, err := insertTaskComment(ctx, tx, id, input.Reporter, authorType, "Root task created ("+*input.RootReason+").\n\n"+*input.Details, nil, actor); err != nil {
			return nil, err
		}
	}
	return readTask(ctx, tx, input.Project, id)
}

func persistTaskRow(ctx context.Context, tx *sql.Tx, input TaskInsert, taskType string, goal *string, routingJSON string, ownerID, ownerJSON, requesterJSON any) (string, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return "", err
	}
	now := time.Now().UnixMilli()
	var rank int64
	if err := tx.QueryRowContext(ctx, "SELECT COALESCE(MAX(rank),0)+1 FROM tasks WHERE project_ident=? AND status='todo'", input.Project).Scan(&rank); err != nil {
		return "", err
	}
	var labels any
	if len(input.Labels) > 0 {
		encoded, _ := json.Marshal(input.Labels)
		labels = string(encoded)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO tasks(id,project_ident,title,description,details,status,rank,labels,hostname,owner_agent_id,owner_origin_json,reporter,created_at,updated_at,task_type,goal,routing_json,requester_json) VALUES(?,?,?,?,?,'todo',?,?,?,?,?,?,?,?,?,?,?,?)`, id.String(), input.Project, input.Title, input.Description, input.Details, rank, labels, input.Hostname, ownerID, ownerJSON, input.Reporter, now, now, taskType, goal, routingJSON, requesterJSON)
	if err != nil {
		return "", err
	}
	return id.String(), nil
}

func hasLabel(labels []string, needle string) bool {
	for _, label := range labels {
		if label == needle {
			return true
		}
	}
	return false
}

// TransitionTask currently handles ordinary active claims and releases. Closing,
// parking, dispatch and delegated transitions require their full workflows.
type TaskTransitionPolicy struct {
	automaticAssignment bool
	completedWork       bool
	HumanRequest        bool
	Abandon             bool
	RequireChangeset    bool
	ConfirmedNoChanges  bool
	CheckGoal           bool
	SelectedGoal        string
}

func (s *Store) TransitionTask(ctx context.Context, project, id, status string, origin *agent.Origin) (*Task, error) {
	return s.ApplyTaskTransition(ctx, project, id, status, origin, TaskTransitionPolicy{})
}

// ApplyTaskTransition validates client queue context and confirmation in the
// same transaction as ownership and status, rather than using a stale pre-read.
func (s *Store) ApplyTaskTransition(ctx context.Context, project, id, status string, origin *agent.Origin, policy TaskTransitionPolicy) (*Task, error) {
	if status != "todo" && status != "in_progress" {
		return nil, ErrTaskUnsupported
	}
	var result *Task
	err := s.taskMutation(ctx, origin, func(tx *sql.Tx, actor *agent.Origin) error {
		var err error
		result, err = transitionActiveTask(ctx, tx, project, id, status, actor, policy)
		return err
	})
	return result, err
}

func transitionActiveTask(ctx context.Context, tx *sql.Tx, project, id, status string, actor *agent.Origin, policy TaskTransitionPolicy) (*Task, error) {

	t, err := readTask(ctx, tx, project, id)
	if err != nil {
		return nil, err
	}
	if t == nil {
		return nil, ErrTaskNotFound
	}
	if err := requireCurrentTaskExecution(ctx, tx, t, actor); err != nil {
		return nil, err
	}
	if err := requireEnrolledTaskExecution(ctx, tx, t.ProjectIdent, actor); err != nil {
		return nil, err
	}
	if status == "in_progress" {
		if err := rejectChatOwner(ctx, tx, actor); err != nil {
			return nil, err
		}
		if t.OwnerOrigin == nil && !policy.automaticAssignment {
			var route TaskRouting
			if json.Unmarshal(t.Routing, &route) == nil && (route.Mode == "machine" || route.Hostname != "") {
				return nil, ErrTaskOwnership
			}
		}
	}
	if policy.HumanRequest && actor != nil {
		return nil, fmt.Errorf("%w: user controls require an ordinary human task request", ErrTaskConflict)
	}
	if t.Status != "todo" && !IsActiveTaskStatus(t.Status) {
		return nil, ErrTaskUnsupported
	}
	if err := ordinaryWorkflowTask(ctx, tx, t); err != nil {
		return nil, err
	}
	if status == "in_progress" && !IsActiveTaskStatus(t.Status) && t.Kind == "delegated" && actor != nil {
		ready, err := taskDelegationReady(ctx, tx, t.ProjectIdent, t.ID)
		if err != nil {
			return nil, err
		}
		if !ready {
			return nil, fmt.Errorf("%w: delegated target must be complete before source inspection", ErrTaskConflict)
		}
	}

	enforceOwner := !policy.HumanRequest || status == "in_progress"
	if enforceOwner && t.OwnerOrigin == nil && (t.OwnerAgentID != nil || IsActiveTaskStatus(t.Status)) {
		return nil, ErrTaskOwnership
	}
	if enforceOwner && t.OwnerOrigin != nil && (actor == nil || actor.SessionID != t.OwnerOrigin.SessionID || actor.InstanceID != t.OwnerOrigin.InstanceID) {
		return nil, ErrTaskOwnership
	}
	if actor != nil && policy.CheckGoal && status == "in_progress" && t.Goal != nil && strings.TrimSpace(policy.SelectedGoal) != *t.Goal {
		return nil, fmt.Errorf("%w: select the task's goal with X-Task-Goal before claiming", ErrTaskConflict)
	}
	if actor != nil && policy.RequireChangeset && status == "todo" && (t.Status != "todo" || t.OwnerOrigin != nil) && !policy.ConfirmedNoChanges {
		return nil, ErrTaskChangeset
	}
	var ownerID, ownerJSON, started any
	if status == "in_progress" {
		if !IsActiveTaskStatus(t.Status) {
			if actor != nil && !platform.Matches(t.Labels, actor.OS) {
				return nil, fmt.Errorf("%w: claiming agent OS does not match the task os: label", ErrTaskConflict)
			}
			if actor == nil {
				required, _ := platform.RequiredOS(t.Labels)
				if required != "" {
					return nil, fmt.Errorf("%w: claiming agent OS is unknown", ErrTaskConflict)
				}
			}
			if err := ensureReviewer(ctx, tx, t, actor); err != nil {
				return nil, err
			}
			if actor != nil && t.OwnerOrigin == nil && !policy.automaticAssignment {
				boundElsewhere, err := taskSessionBoundElsewhere(ctx, tx, t.ID, actor.SessionID, true)
				if err != nil {
					return nil, err
				}
				if boundElsewhere {
					return nil, fmt.Errorf("%w: this session is bound to another task; queued work requires a fresh task session", ErrTaskConflict)
				}
			}
			started = time.Now().UnixMilli()
			if actor != nil {
				ownerID = actor.SessionID
				encoded, _ := json.Marshal(actor)
				ownerJSON = string(encoded)
			}
		} else {
			started = t.StartedAt
			ownerID = t.OwnerAgentID
			if t.OwnerOrigin != nil {
				encoded, _ := json.Marshal(t.OwnerOrigin)
				ownerJSON = string(encoded)
			}
		}
	}
	if _, err := tx.ExecContext(ctx, "UPDATE tasks SET status=?,owner_agent_id=?,owner_origin_json=?,started_at=?,updated_at=? WHERE id=? AND project_ident=?", status, ownerID, ownerJSON, started, time.Now().UnixMilli(), id, t.ProjectIdent); err != nil {
		return nil, err
	}

	// A reviewer that releases a review is not offered that review again.
	if exclude := "review-exclude:"; status == "todo" && actor != nil && t.OwnerOrigin != nil && hasLabel(t.Labels, "task-review") {
		labels := t.Labels
		for _, marker := range []string{exclude + actor.SessionID, "review-declined:" + actor.SessionID} {
			if !hasLabel(labels, marker) {
				labels = append(labels, marker)
			}
		}
		raw, _ := json.Marshal(labels)
		if _, err := tx.ExecContext(ctx, "UPDATE tasks SET labels=? WHERE id=?", string(raw), t.ID); err != nil {
			return nil, err
		}
	}
	// Updating review labels clears older release records. Record this release
	// after all task edits, including releases from the stalled state.
	if status == "todo" && actor != nil && t.OwnerOrigin != nil && *t.OwnerOrigin == *actor {
		if _, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO assignment_releases(task_id,session_id,instance_id) VALUES(?,?,?)", t.ID, actor.SessionID, actor.InstanceID); err != nil {
			return nil, err
		}
	}
	updated, err := readTask(ctx, tx, project, id)
	if err != nil {
		return nil, err
	}
	if !IsActiveTaskStatus(t.Status) && status == "in_progress" && t.Kind == "delegated" {
		if err := recordDelegationInspection(ctx, tx, t, actor); err != nil {
			return nil, err
		}
	}
	return updated, nil
}

// Allocation checks live ownership and task threads. A closed offer can
// retain its owner without ever having run. Direct claims also check prior
// ownership, which may have started without opening a task thread.
func taskSessionBoundElsewhere(ctx context.Context, q queryer, taskID, sessionID string, directClaim bool) (bool, error) {
	var bound bool
	err := q.QueryRowContext(ctx, `SELECT CASE WHEN EXISTS(
 SELECT 1 FROM amux_agent_sessions s JOIN amux_agents a ON a.id=s.agent_id
 WHERE s.session_id=?2 AND a.chat=0
 ) THEN
 EXISTS(SELECT 1 FROM tasks WHERE id<>?1 AND owner_agent_id=?2
   AND (?3 OR status IN ('todo','in_progress','stalled')))
 OR EXISTS(SELECT 1 FROM amux_threads WHERE task_id<>?1 AND json_extract(owner_json,'$.session_id')=?2)
 OR CASE WHEN ?3 THEN EXISTS(SELECT 1 FROM task_events WHERE kind='task_assigned'
   AND json_extract(task_json,'$.status') IN ('in_progress','stalled')
   AND json_extract(task_json,'$.id')<>?1 AND json_extract(task_json,'$.owner_origin.session_id')=?2)
 ELSE 0 END
 ELSE 0 END`,
		taskID, sessionID, directClaim).Scan(&bound)
	return bound, err
}

func (s *Store) Task(ctx context.Context, project, id string) (*TaskDetail, error) {
	return s.TaskRecent(ctx, project, id, nil)
}

func (s *Store) TaskRecent(ctx context.Context, project, id string, limit *uint64) (*TaskDetail, error) {
	// A read transaction keeps the task and its comments in one consistent view.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	t, err := readTask(ctx, tx, project, id)
	if err != nil || t == nil {
		return nil, err
	}
	if t.Status == "todo" {
		view, err := readQueueView(ctx, tx, time.Now().UnixMilli())
		if err != nil {
			return nil, err
		}
		if t.QueueReason, err = view.reason(ctx, tx, *t); err != nil {
			return nil, err
		}
	}
	comments, err := readTaskComments(ctx, tx, id, limit)
	if err != nil {
		return nil, err
	}
	var count int64
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM task_comments WHERE task_id=?", id).Scan(&count); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &TaskDetail{Task: *t, Comments: comments, CommentCount: count}, nil
}
func readTaskComments(ctx context.Context, q queryer, id string, limit *uint64) ([]TaskComment, error) {
	count := int64(-1)
	if limit != nil {
		if *limit > uint64(1<<63-1) {
			count = 1<<63 - 1
		} else {
			count = int64(*limit)
		}
	}
	rows, err := q.QueryContext(ctx, `SELECT id,task_id,author,author_type,content,created_at,hostname,origin_json,
 (SELECT attribution_json FROM amux_task_comment_authors WHERE comment_id=task_comments.id)
 FROM task_comments WHERE task_id=? ORDER BY created_at DESC,rowid DESC LIMIT ?`, id, count)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []TaskComment{}
	for rows.Next() {
		var c TaskComment
		var raw, attribution *string
		if err := rows.Scan(&c.ID, &c.TaskID, &c.Author, &c.AuthorType, &c.Content, &c.CreatedAt, &c.Hostname, &raw, &attribution); err != nil {
			return nil, err
		}
		if attribution != nil {
			if err := json.Unmarshal([]byte(*attribution), &c.Attribution); err != nil {
				return nil, err
			}
		}
		if raw != nil {
			if err := json.Unmarshal([]byte(*raw), &c.Origin); err != nil {
				return nil, err
			}
		}
		if limit != nil {
			c.Content = capTaskComment(c.Content)
		}
		result = append(result, c)
	}
	for left, right := 0, len(result)-1; left < right; left, right = left+1, right-1 {
		result[left], result[right] = result[right], result[left]
	}
	return result, rows.Err()
}
func capTaskComment(content string) string {
	const limit = 65536
	const marker = "\n…[truncated]"
	if len(content) <= limit {
		return content
	}
	end := limit - len(marker)
	for end > 0 && !utf8.RuneStart(content[end]) {
		end--
	}
	return content[:end] + marker
}
func insertTaskComment(ctx context.Context, q queryer, id, author, authorType, content string, hostname *string, origin *agent.Origin) (*TaskComment, error) {
	if authorType != "agent" && authorType != "user" && authorType != "system" {
		return nil, fmt.Errorf("invalid author_type")
	}
	if hostname != nil {
		clean := strings.TrimSpace(*hostname)
		hostname = &clean
		if clean == "" {
			hostname = nil
		} else if len(clean) > 255 || strings.IndexFunc(clean, unicode.IsControl) >= 0 {
			return nil, fmt.Errorf("invalid comment hostname")
		}
	}
	commentID, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}
	now := time.Now().UnixMilli()
	content = capTaskComment(content)
	var raw any
	var attribution *agent.Attribution
	if origin != nil {
		encoded, _ := json.Marshal(origin)
		raw = string(encoded)
		if authorType == "agent" {
			attribution, err = readActionAttribution(ctx, q, *origin)
			if err != nil {
				return nil, err
			}
			if attribution != nil {
				author = attribution.DisplayName
			}
		}
	}
	if _, err := q.ExecContext(ctx, "INSERT INTO task_comments(id,task_id,author,author_type,content,created_at,hostname,origin_json) VALUES(?,?,?,?,?,?,?,?)", commentID.String(), id, author, authorType, content, now, hostname, raw); err != nil {
		return nil, err
	}
	if _, err := q.ExecContext(ctx, "UPDATE tasks SET updated_at=? WHERE id=?", now, id); err != nil {
		return nil, err
	}
	if authorType == "agent" {
		if _, err := resumeStalledTask(ctx, q, id, origin); err != nil {
			return nil, err
		}
	}
	return &TaskComment{ID: commentID.String(), TaskID: id, Author: author, AuthorType: authorType, Content: content, CreatedAt: now, Hostname: hostname, Origin: origin, Attribution: attribution}, nil
}
func (s *Store) AddTaskComment(ctx context.Context, project, id, author, authorType, content string, hostname *string, origin *agent.Origin) (*TaskComment, error) {
	return s.addTaskComment(ctx, project, id, author, authorType, content, hostname, origin, "", false, false)
}

// ReopenTaskWithComment posts a comment that reports a problem the task's
// agent must fix. A done task returns to the queue reserved for the agent that
// finished it. On a task that is still open it is an ordinary comment.
func (s *Store) ReopenTaskWithComment(ctx context.Context, project, id, author, authorType, content string, hostname *string, origin *agent.Origin) (*TaskComment, error) {
	return s.addTaskComment(ctx, project, id, author, authorType, content, hostname, origin, "", true, false)
}

// AnswerTaskQuestion posts a user comment that answers exactly one open
// question on the task. Other open questions stay open.
func (s *Store) AnswerTaskQuestion(ctx context.Context, project, taskID, questionID, content string) (*TaskComment, error) {
	if strings.TrimSpace(questionID) == "" {
		return nil, fmt.Errorf("%w: question_id is required", ErrTaskQuestionInput)
	}
	return s.addTaskComment(ctx, project, taskID, "user", "user", content, nil, nil, questionID, false, false)
}

// NudgeTask prompts the current worker or routes the task to a checked-out machine.
func (s *Store) NudgeTask(ctx context.Context, project, id string) (*TaskComment, error) {
	return s.addTaskComment(ctx, project, id, "user", "user", TaskNudgeComment, nil, nil, "", false, true)
}

const TaskNudgeComment = "Please resume work on this task and address its latest comments."

func (s *Store) addTaskComment(ctx context.Context, project, id, author, authorType, content string, hostname *string, origin *agent.Origin, questionID string, reopen, nudge bool) (*TaskComment, error) {
	var result *TaskComment
	queued := false
	err := s.taskMutation(ctx, origin, func(tx *sql.Tx, actor *agent.Origin) error {
		t, err := readTask(ctx, tx, project, id)
		if err != nil {
			return err
		}
		if t == nil {
			return ErrTaskNotFound
		}
		if actor != nil {
			if err := requireCurrentTaskExecution(ctx, tx, t, actor); err != nil {
				return err
			}
			if _, err := readAgentAttribution(ctx, tx, t.ProjectIdent, *actor); err != nil {
				return err
			}
		}
		if nudge && t.Status != "done" && t.Status != "user_review" && t.Status != "todo" && !IsActiveTaskStatus(t.Status) {
			return fmt.Errorf("%w: task is %s", ErrTaskConflict, t.Status)
		}
		if reopen {
			switch {
			case t.Status == "cancelled":
				return fmt.Errorf("%w: a cancelled task cannot be reopened; create a new task instead", ErrTaskConflict)
			case t.Status == "done" && t.OwnerOrigin == nil && t.CompletionOwner == nil:
				return fmt.Errorf("%w: this done task has no agent to return to; create a new task instead", ErrTaskConflict)
			case t.Status == "done":
				if err := ordinaryWorkflowTask(ctx, tx, t); err != nil {
					return err
				}
				if err := reopenDoneTask(ctx, tx, t); err != nil {
					return err
				}
			}
		}
		human := authorType == "user" && actor == nil && strings.TrimSpace(content) != ""
		if human && t.DelegatedToTaskID == nil {
			t, err = resumeCommentedTask(ctx, tx, t)
			if err != nil {
				return err
			}
		}
		if questionID != "" {
			if authorType != "user" || actor != nil {
				return fmt.Errorf("%w: only the user can answer a question", ErrTaskOwnership)
			}
			question, err := openTaskQuestionText(ctx, tx, id, questionID)
			if err != nil {
				return err
			}
			content = TaskAnswerComment(question, content)
		}
		result, err = insertTaskComment(ctx, tx, id, author, authorType, content, hostname, actor)
		if err != nil || authorType == "system" {
			return err
		}
		if questionID != "" {
			if err := answerTaskQuestion(ctx, tx, id, questionID, result.ID, result.CreatedAt); err != nil {
				return err
			}
			if err := queueAnsweredTask(ctx, tx, t, result); err != nil {
				return err
			}
		} else if authorType == "agent" || authorType == "user" {
			if human && t.DelegatedToTaskID == nil {
				if err := routeTaskComment(ctx, tx, t, nudge); err != nil {
					return err
				}
			}
			if queued, err = queueTaskComment(ctx, tx, t, result); err != nil {
				return err
			}
		}
		if delegation, err := delegationBySource(ctx, tx, project, id); err != nil {
			return err
		} else if delegation != nil {
			body := fmt.Sprintf("Sender project `%s`, ticket `%s`:\n\n%s: %s", delegation.SourceProjectIdent, delegation.SourceTaskID, result.Author, content)
			mirrored, err := insertTaskComment(ctx, tx, delegation.TargetTaskID, "agent-gateway", "system", capTaskComment(body), nil, actor)
			if err != nil {
				return err
			}
			// An answer resumes the worker that asked the question. Keep its
			// mirrored record without reopening work in the other project.
			if questionID != "" {
				return nil
			}
			target, err := readTask(ctx, tx, delegation.TargetProjectIdent, delegation.TargetTaskID)
			if err != nil {
				return err
			}
			if target == nil {
				return ErrTaskNotFound
			}
			if human {
				target, err = resumeCommentedTask(ctx, tx, target)
				if err != nil {
					return err
				}
			}
			if err := routeTaskComment(ctx, tx, target, nudge); err != nil {
				return err
			}
			delivered, err := queueTaskComment(ctx, tx, target, mirrored)
			queued = queued || delivered
			if err != nil {
				return err
			}
		}
		if delegation, err := delegationByTarget(ctx, tx, project, id); err != nil {
			return err
		} else if delegation != nil {
			body := fmt.Sprintf("New comment on delegated task `%s` from project `%s`:\n\n%s: %s", delegation.SourceTaskID, delegation.TargetProjectIdent, result.Author, content)
			if _, err := insertDelegationNudge(ctx, tx, delegation.SourceProjectIdent, "Delegated task comment added", body); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil && (questionID != "" || queued) {
		s.wakeConversations()
	}
	return result, err
}

// queueTaskComment delivers a human, delegated, or peer comment to the agent
// that works on the task, as a prompt in its task conversation. A running
// agent receives it during its turn and a parked agent is hosted again to
// read it. The comment ID is the command ID, so the notifier does not send the
// owner the same comment twice. It reports whether a prompt was queued; a
// task without a started conversation leaves delivery to the notifier.
func queueTaskComment(ctx context.Context, tx *sql.Tx, task *Task, comment *TaskComment) (bool, error) {
	if task.OwnerOrigin == nil || (comment.Origin == nil && comment.AuthorType != "user" && comment.AuthorType != "system") || (comment.Origin != nil && comment.Origin.SessionID == task.OwnerOrigin.SessionID) {
		return false, nil
	}
	var ready bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM amux_thread_runs r
 JOIN amux_threads c ON c.id=r.conversation_id JOIN tasks t ON t.id=r.task_id
 WHERE t.id=? AND c.id=t.id AND t.owner_origin_json=c.owner_json AND t.status IN ('in_progress','stalled')
 AND NOT EXISTS(SELECT 1 FROM thread_revoked v WHERE v.conversation_id=c.id))`, task.ID).Scan(&ready)
	if err != nil || !ready {
		return false, err
	}
	text := fmt.Sprintf("[Amux task comment] %s commented on your task %s:\n\n%s\n\nTake it into account in your work. Reply with task_comment on this task when an answer is needed.", comment.Author, task.ID, comment.Content)
	_, err = enqueueConversationCommandIn(ctx, tx, task.ProjectIdent, task.ID, comment.ID, conversation.Command{Kind: "prompt", Text: text})
	if errors.Is(err, ErrConversationConflict) {
		// The prompt queue is full. The comment stays on the task.
		return false, nil
	}
	return err == nil, err
}
