package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"
	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/identity/agent"
)

type TaskListOptions struct {
	Statuses     []string
	IncludeStale bool
	AllGoals     bool
}

type TaskCreateInput struct {
	Title           string                            `json:"title"`
	ParentID        *string                           `json:"parent_task_id,omitempty"`
	RootReason      *string                           `json:"root_reason,omitempty"`
	Specification   *string                           `json:"specification,omitempty"`
	Goal            json.RawMessage                   `json:"goal,omitempty"`
	Labels          []string                          `json:"labels,omitempty"`
	Description     *string                           `json:"description,omitempty"`
	Hostname        *string                           `json:"hostname,omitempty"`
	Reporter        *string                           `json:"reporter,omitempty"`
	Requester       *storage.RegisteredTargetIdentity `json:"requester,omitempty"`
	CanonicalRemote *string                           `json:"canonical_remote,omitempty"`
	Routing         *TaskRouting                      `json:"routing,omitempty"`
}

// CreateTask creates a task as the authenticated human caller and returns the
// validated task acknowledgement.
func (c *Client) CreateTask(ctx context.Context, project string, input TaskCreateInput) (*storage.Task, error) {
	raw, err := c.TaskCreate(ctx, project, input, nil, nil)
	if err != nil {
		return nil, err
	}
	return taskAcknowledgement(raw, project, "")
}

// AddTaskComment adds a human-authored comment and returns its validated
// acknowledgement.
func (c *Client) AddTaskComment(ctx context.Context, project, taskID, content string) (*storage.TaskComment, error) {
	raw, err := c.TaskComment(ctx, project, taskID, content, nil)
	if err != nil {
		return nil, err
	}
	return userCommentAcknowledgement(raw, taskID, content)
}

func (c *Client) NudgeTask(ctx context.Context, project, taskID string) (*storage.TaskComment, error) {
	var raw json.RawMessage
	input := map[string]any{"content": storage.TaskNudgeComment, "nudge": true}
	if err := c.do(ctx, "POST", taskPath(project)+"/"+url.PathEscape(taskID)+"/comments", input, nil, &raw); err != nil {
		var response *HTTPError
		if errors.As(err, &response) && response.Code == "project_not_checked_out" {
			return nil, storage.ErrProjectNotCheckedOut
		}
		return nil, err
	}
	return userCommentAcknowledgement(raw, taskID, storage.TaskNudgeComment)
}

// AnswerTaskQuestion posts a user answer that closes one open question. The
// gateway records the answer quoted under its question text.
func (c *Client) AnswerTaskQuestion(ctx context.Context, project, taskID, questionID, question, content string) (*storage.TaskComment, error) {
	input := struct {
		Content    string `json:"content"`
		Author     string `json:"author"`
		Kind       string `json:"author_type"`
		QuestionID string `json:"question_id"`
	}{content, "user", "user", questionID}
	var raw json.RawMessage
	if err := c.do(ctx, "POST", taskPath(project)+"/"+url.PathEscape(taskID)+"/comments", input, nil, &raw); err != nil {
		return nil, err
	}
	return userCommentAcknowledgement(raw, taskID, storage.TaskAnswerComment(question, content))
}

func userCommentAcknowledgement(raw json.RawMessage, taskID, content string) (*storage.TaskComment, error) {
	var comment storage.TaskComment
	if json.Unmarshal(raw, &comment) != nil || comment.TaskID != taskID || comment.Author != "user" || comment.AuthorType != "user" || comment.Content != content || comment.Origin != nil {
		return nil, fmt.Errorf("gateway comment acknowledgement did not match the requested task, content, or human provenance")
	}
	id, err := uuid.Parse(comment.ID)
	if err != nil || id == uuid.Nil {
		return nil, fmt.Errorf("gateway comment acknowledgement had an invalid ID")
	}
	return &comment, nil
}

func (c *Client) SetReleasePending(ctx context.Context, project string, pending bool) error {
	return c.do(ctx, "PUT", "/v1/projects/"+url.PathEscape(project)+"/release-wait", map[string]bool{"pending": pending}, nil, nil)
}

func taskPath(project string) string { return "/v1/projects/" + url.PathEscape(project) + "/tasks" }

func (c *Client) TaskList(ctx context.Context, project string, options TaskListOptions, origin *agent.Origin, goal *string) ([]storage.TaskSummary, error) {
	query := url.Values{}
	if len(options.Statuses) > 0 {
		query.Set("status", strings.Join(options.Statuses, ","))
	}
	if options.IncludeStale {
		query.Set("include_stale", "true")
	}
	if options.AllGoals {
		query.Set("all_goals", "true")
	}
	if goal != nil {
		query.Set("goal", *goal)
	}
	var result []storage.TaskSummary
	err := c.doTaskGoal(ctx, "GET", taskPath(project)+"?"+query.Encode(), nil, origin, goal, &result)
	return result, err
}

func (c *Client) TaskRead(ctx context.Context, project, id string, comments uint64) (json.RawMessage, error) {
	var result json.RawMessage
	err := c.do(ctx, "GET", taskPath(project)+"/"+url.PathEscape(id)+"?comments="+strconv.FormatUint(comments, 10), nil, nil, &result)
	if err == nil {
		_, err = taskAcknowledgement(result, project, id)
	}
	return result, err
}

func (c *Client) TaskCreate(ctx context.Context, project string, input TaskCreateInput, origin *agent.Origin, goal *string) (json.RawMessage, error) {
	routed := input.Routing != nil
	if routed {
		if origin != nil {
			return nil, fmt.Errorf("routed task creation requires a human caller")
		}
		if input.Requester != nil {
			return nil, fmt.Errorf("routed task creation does not support a requester subscription")
		}
		if err := c.validateCreateRouting(ctx, project, &input); err != nil {
			return nil, err
		}
		if input.Routing.Mode == TaskRoutingAuto {
			input.Routing = nil
		}
	} else if input.CanonicalRemote != nil {
		return nil, fmt.Errorf("canonical_remote is supported only with routed task creation")
	}
	if input.Requester != nil {
		if err := validateRequesterTarget(input.Requester, origin); err != nil {
			return nil, err
		}
		if err := c.RequireRequesterSubscriptions(ctx); err != nil {
			return nil, err
		}
	}
	if input.Reporter == nil && origin != nil {
		reporter := origin.SessionID
		input.Reporter = &reporter
	}
	var result json.RawMessage
	err := c.doTaskGoal(ctx, "POST", taskPath(project), input, origin, goal, &result)
	if err != nil && routed {
		return result, fmt.Errorf("routed task creation not confirmed; inspect the task before retrying: %w", err)
	}
	if err == nil {
		var task *storage.Task
		task, err = taskAcknowledgement(result, project, "")
		if err == nil {
			id, parseErr := uuid.Parse(task.ID)
			if parseErr != nil || id == uuid.Nil || (input.ParentID == nil && task.Parent != nil) || (input.ParentID != nil && (task.Parent == nil || task.Parent.ID != *input.ParentID || task.Parent.ProjectIdent != projectid.NormalizeIdent(project))) {
				err = fmt.Errorf("gateway did not acknowledge the requested task hierarchy")
			}
		}
		if err == nil && input.Requester != nil {
			err = requesterAcknowledgement(result, input.Requester)
		}
		if err == nil && routed && input.Routing != nil {
			err = routedTaskAcknowledgement(task, *input.Routing)
		}
	}
	if err != nil && routed {
		return result, fmt.Errorf("routed task creation not confirmed; inspect the task before retrying: %w", err)
	}
	if err != nil && input.Requester != nil {
		return result, fmt.Errorf("requester creation not confirmed; inspect the task before retrying: %w", err)
	}
	return result, err
}

func (c *Client) TaskUpdate(ctx context.Context, project, id string, input storage.TaskWorkflowUpdate, origin *agent.Origin, goal *string) (json.RawMessage, error) {
	var result json.RawMessage
	err := c.doTaskGoal(ctx, "PATCH", taskPath(project)+"/"+url.PathEscape(id), input, origin, goal, &result)
	if err == nil {
		var task *storage.Task
		task, err = taskAcknowledgement(result, project, id)
		if err == nil && input.Status != "" && task.Status != input.Status {
			err = fmt.Errorf("gateway did not acknowledge the requested task status")
		}
		if err == nil && input.Status == "in_progress" && origin != nil && (task.OwnerOrigin == nil || *task.OwnerOrigin != *origin) {
			err = fmt.Errorf("gateway did not acknowledge the claiming execution")
		}
		if err == nil && input.Rank != nil && task.Rank != *input.Rank {
			err = fmt.Errorf("gateway did not acknowledge the requested rank")
		}
		if err == nil && input.Status == "" && input.Labels != nil && strings.TrimSpace(string(input.Labels)) != "null" {
			var labels []string
			if json.Unmarshal(input.Labels, &labels) != nil || !slices.Equal(task.Labels, labels) {
				err = fmt.Errorf("gateway did not acknowledge the requested labels")
			}
		}
	}
	return result, err
}

func (c *Client) TaskConfirm(ctx context.Context, project, id string, taskType *string, changeset json.RawMessage, origin *agent.Origin) (json.RawMessage, error) {
	var result json.RawMessage
	input := struct {
		TaskType  *string         `json:"task_type,omitempty"`
		Changeset json.RawMessage `json:"changeset,omitempty"`
	}{taskType, changeset}
	err := c.do(ctx, "POST", taskPath(project)+"/"+url.PathEscape(id)+"/confirmation", input, origin, &result)
	if err == nil {
		var hint struct {
			TaskID   string `json:"task_id"`
			NextTool string `json:"next_tool"`
		}
		if json.Unmarshal(result, &hint) == nil && hint.TaskID != "" {
			if hint.TaskID != id || hint.NextTool != "task_set_changeset" {
				err = fmt.Errorf("gateway confirmation did not match the task")
			}
		} else {
			_, err = taskAcknowledgement(result, project, id)
		}
	}
	return result, err
}

func (c *Client) TaskComment(ctx context.Context, project, id, content string, origin *agent.Origin) (json.RawMessage, error) {
	author, kind := "user", "user"
	if origin != nil {
		author, kind = origin.SessionID, "agent"
	}
	input := struct {
		Content string `json:"content"`
		Author  string `json:"author"`
		Kind    string `json:"author_type"`
	}{content, author, kind}
	var result json.RawMessage
	err := c.do(ctx, "POST", taskPath(project)+"/"+url.PathEscape(id)+"/comments", input, origin, &result)
	if err == nil {
		var comment storage.TaskComment
		parseErr := json.Unmarshal(result, &comment)
		commentID, idErr := uuid.Parse(comment.ID)
		authorMatches := comment.Author == author && comment.Origin == nil && comment.Attribution == nil
		if origin != nil {
			authorMatches = comment.Origin != nil && *comment.Origin == *origin && agent.MatchesAuthor(comment.Author, comment.Attribution, *origin)
		}
		if parseErr != nil || idErr != nil || commentID == uuid.Nil || comment.TaskID != id || comment.Content != content || comment.AuthorType != kind || !authorMatches {
			err = fmt.Errorf("gateway comment did not match the task or author")
		}
	}
	return result, err
}

func taskAcknowledgement(raw json.RawMessage, project, id string) (*storage.Task, error) {
	var task storage.Task
	if json.Unmarshal(raw, &task) != nil {
		return nil, fmt.Errorf("gateway task response did not match the requested scope")
	}
	if err := validateTaskAcknowledgement(&task, project, id); err != nil {
		return nil, err
	}
	return &task, nil
}

func validateTaskAcknowledgement(task *storage.Task, project, id string) error {
	if task == nil || task.ID == "" || (id != "" && task.ID != id) || task.ProjectIdent != projectid.NormalizeIdent(project) {
		return fmt.Errorf("gateway task response did not match the requested scope")
	}
	if !storage.IsValidTaskStatus(task.Status) {
		return fmt.Errorf("gateway task response has an invalid status")
	}
	return nil
}

// AskTaskQuestion records a question from the task's owning agent.
func (c *Client) AskTaskQuestion(ctx context.Context, project, id, question string, options []string, origin *agent.Origin) (json.RawMessage, error) {
	if origin == nil {
		return nil, fmt.Errorf("questions require an agent origin")
	}
	input := struct {
		Question string   `json:"question"`
		Options  []string `json:"options,omitempty"`
	}{question, options}
	var result json.RawMessage
	err := c.do(ctx, "POST", taskPath(project)+"/"+url.PathEscape(id)+"/questions", input, origin, &result)
	return result, err
}

// OpenTaskQuestions lists unanswered agent questions across all projects.
func (c *Client) OpenTaskQuestions(ctx context.Context) ([]storage.TaskQuestion, error) {
	return c.OpenProjectTaskQuestions(ctx, "")
}

// OpenProjectTaskQuestions lists unanswered agent questions in a project.
func (c *Client) OpenProjectTaskQuestions(ctx context.Context, project string) ([]storage.TaskQuestion, error) {
	var result []storage.TaskQuestion
	path := "/v1/questions"
	if project != "" {
		path += "?project=" + url.QueryEscape(project)
	}
	err := c.do(ctx, "GET", path, nil, nil, &result)
	return result, err
}

func (c *Client) ReportTaskStarted(ctx context.Context, project, id string, origin *agent.Origin) (json.RawMessage, error) {
	raw, err := c.TaskRead(ctx, project, id, 0)
	if err != nil {
		return nil, err
	}
	var task storage.Task
	if err := json.Unmarshal(raw, &task); err != nil {
		return nil, fmt.Errorf("invalid task response")
	}
	if !storage.IsActiveTaskStatus(task.Status) || task.OwnerOrigin == nil || *task.OwnerOrigin != *origin {
		return nil, fmt.Errorf("started requires an active task owned by this exact native session and instance")
	}
	return c.TaskComment(ctx, project, id, fmt.Sprintf("Agent reports execution started: session=%s instance=%s; recorded as a comment, not an atomic gateway lifecycle transition", origin.SessionID, origin.InstanceID), origin)
}

func (c *Client) ReleaseTask(ctx context.Context, project, id string, origin *agent.Origin, goal *string, change json.RawMessage) (json.RawMessage, error) {
	if origin != nil {
		raw, err := c.TaskRead(ctx, project, id, 0)
		if err != nil {
			return nil, err
		}
		var task storage.Task
		if json.Unmarshal(raw, &task) != nil {
			return nil, fmt.Errorf("invalid task response")
		}
		if !storage.IsActiveTaskStatus(task.Status) || task.OwnerOrigin == nil || *task.OwnerOrigin != *origin {
			return nil, fmt.Errorf("only the exact owning execution may release this active task; no status update was sent")
		}
	}
	return c.TaskUpdate(ctx, project, id, storage.TaskWorkflowUpdate{Status: "todo", Changeset: change}, origin, goal)
}

// TaskIssues lists the projects whose delegated tasks no machine can run.
func (c *Client) TaskIssues(ctx context.Context) ([]storage.ProjectIssues, error) {
	var result []storage.ProjectIssues
	err := c.do(ctx, "GET", "/v1/task-issues", nil, nil, &result)
	return result, err
}
