package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/nitecon/amux/tasks/platform"
)

// queueView is what one read needs to say why queued tasks have not started:
// the live task agent sessions and the machines' task agent limits.
type queueView struct {
	peers  []AgentPresence
	policy machinePolicy
}

// readQueueView reads the sessions automatic assignment considers, without the
// idle filter: a busy machine still explains why a task waits.
func readQueueView(ctx context.Context, q queryer, nowMS int64) (queueView, error) {
	presence, observed, err := livePresenceSnapshot(ctx, q, nowMS)
	if err != nil {
		return queueView{}, err
	}
	disabled, err := disabledProviders(ctx, q)
	if err != nil {
		return queueView{}, err
	}
	chat, err := sessionSet(ctx, q, `SELECT s.session_id FROM amux_agent_sessions s JOIN amux_agents a ON a.id=s.agent_id WHERE a.chat=1`)
	if err != nil {
		return queueView{}, err
	}
	view := queueView{}
	for _, agent := range presence {
		if agent.State == "gone" || !agent.AutoAssign || agent.Source == "" || observed-agent.SeenAt >= presenceGoneAfter ||
			chat[agent.Origin.SessionID] || disabled[agent.Origin.Provider] {
			continue
		}
		view.peers = append(view.peers, agent)
	}
	view.policy, err = readMachinePolicy(ctx, q)
	return view, err
}

// explain says in one line what a queued task waits on, and whether that is
// the absence of any machine that could run it. A task that is not
// queued has no reason.
func (v queueView) explain(ctx context.Context, q queryer, task Task) (string, bool, error) {
	if task.Status != "todo" {
		return "", false, nil
	}
	if task.WaitingOnUser {
		return "Waiting for your answer to its question", false, nil
	}
	if (task.Kind == "delegated" || task.DelegatedToTaskID != nil) && !task.DelegationReady {
		var project, id, status string
		err := q.QueryRowContext(ctx, `SELECT d.target_project_ident,d.target_task_id,target.status FROM task_delegations d
 JOIN tasks target ON target.id=d.target_task_id AND target.project_ident=d.target_project_ident
 WHERE d.source_project_ident=? AND d.source_task_id=?`, task.ProjectIdent, task.ID).Scan(&project, &id, &status)
		if err == sql.ErrNoRows {
			return "Waiting on a delegated task that no longer exists", false, nil
		}
		if err != nil {
			return "", false, err
		}
		return fmt.Sprintf("Waiting on %s task %s (%s)", project, shortTaskID(id), strings.ReplaceAll(status, "_", " ")), false, nil
	}
	if task.OwnerOrigin != nil {
		for _, peer := range v.peers {
			if peer.Origin.SessionID == task.OwnerOrigin.SessionID {
				return "Offered to its agent on " + machineName(peer.Hostname) + "; waiting for it to start", false, nil
			}
		}
		return "Reserved for an agent that is not running", false, nil
	}
	var routing struct {
		Mode     string `json:"mode"`
		Hostname string `json:"hostname"`
	}
	_ = json.Unmarshal(task.Routing, &routing)
	if routing.Mode == "session" {
		return "Routed to one agent session that has not taken it", false, nil
	}
	var online, fitting []AgentPresence
	for _, peer := range v.peers {
		if peer.ProjectIdent != task.ProjectIdent || (routing.Hostname != "" && machineKey(peer.Hostname) != machineKey(&routing.Hostname)) {
			continue
		}
		online = append(online, peer)
		if platform.Matches(task.Labels, peer.Origin.OS) {
			fitting = append(fitting, peer)
		}
	}
	if len(online) == 0 {
		if routing.Hostname != "" {
			return "Waiting for machine " + routing.Hostname + " to run agents for this project", true, nil
		}
		return "No machine is running agents for this project", true, nil
	}
	if len(fitting) == 0 {
		if routing.Hostname != "" {
			return "Machine " + routing.Hostname + " does not meet this task's platform requirement", true, nil
		}
		return "No online machine meets this task's platform requirement", true, nil
	}
	full := map[string]bool{}
	for _, peer := range fitting {
		if v.policy.free(peer.Hostname) > 0 {
			return "Waiting for an idle agent", false, nil
		}
		full[machineName(peer.Hostname)] = true
	}
	names := make([]string, 0, len(full))
	for name := range full {
		names = append(names, name)
	}
	sort.Strings(names)
	return "All task agent slots are in use on " + strings.Join(names, ", "), false, nil
}

func machineName(hostname *string) string {
	if hostname == nil || *hostname == "" {
		return "an unnamed machine"
	}
	return *hostname
}

func shortTaskID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// reason says in one line what a queued task waits on.
func (v queueView) reason(ctx context.Context, q queryer, task Task) (string, error) {
	reason, _, err := v.explain(ctx, q, task)
	return reason, err
}

// TaskIssue is a delegated task that no machine can currently run.
type TaskIssue struct {
	TaskID             string `json:"task_id"`
	Title              string `json:"title"`
	SourceProjectIdent string `json:"source_project_ident"`
	SourceTaskID       string `json:"source_task_id"`
	CreatedAt          int64  `json:"created_at"`
	Reason             string `json:"reason"`
}

// ProjectIssues lists one target project's delegated tasks without a runner,
// oldest first, and when a task agent for the project was last seen.
type ProjectIssues struct {
	ProjectIdent       string      `json:"project_ident"`
	Tasks              []TaskIssue `json:"tasks"`
	LastRunnerSeenAt   *int64      `json:"last_runner_seen_at"`
	LastRunnerHostname *string     `json:"last_runner_hostname"`
}

// TaskIssues lists the projects holding queued delegated tasks that no machine
// can run, ordered by their oldest such task.
func (s *Store) TaskIssues(ctx context.Context) ([]ProjectIssues, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT d.target_project_ident,d.target_task_id,d.source_project_ident,d.source_task_id
 FROM task_delegations d JOIN tasks t ON t.id=d.target_task_id AND t.project_ident=d.target_project_ident
 WHERE t.status='todo' ORDER BY t.created_at,t.id`)
	if err != nil {
		return nil, err
	}
	var links []TaskDelegation
	for rows.Next() {
		var link TaskDelegation
		if err := rows.Scan(&link.TargetProjectIdent, &link.TargetTaskID, &link.SourceProjectIdent, &link.SourceTaskID); err != nil {
			rows.Close()
			return nil, err
		}
		links = append(links, link)
	}
	// Next closes the rows when it fails, so Close alone would report a failed
	// read as an empty list.
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	result := []ProjectIssues{}
	if len(links) == 0 {
		return result, nil
	}
	view, err := readQueueView(ctx, tx, time.Now().UnixMilli())
	if err != nil {
		return nil, err
	}
	index := map[string]int{}
	for _, link := range links {
		task, err := readTask(ctx, tx, link.TargetProjectIdent, link.TargetTaskID)
		if err != nil {
			return nil, err
		}
		if task == nil {
			continue
		}
		reason, noRunner, err := view.explain(ctx, tx, *task)
		if err != nil {
			return nil, err
		}
		if !noRunner {
			continue
		}
		at, ok := index[task.ProjectIdent]
		if !ok {
			at = len(result)
			index[task.ProjectIdent] = at
			project := ProjectIssues{ProjectIdent: task.ProjectIdent}
			var seen sql.NullInt64
			var hostname sql.NullString
			err := tx.QueryRowContext(ctx, `SELECT p.seen_at,p.hostname FROM amux_presence_agents p
 WHERE lower(trim(p.project_ident))=? AND p.auto_assign=1
 AND NOT EXISTS(SELECT 1 FROM amux_agent_sessions s JOIN amux_agents a ON a.id=s.agent_id WHERE a.chat=1 AND s.session_id=p.session_id)
 ORDER BY p.seen_at DESC LIMIT 1`, task.ProjectIdent).Scan(&seen, &hostname)
			if err != nil && err != sql.ErrNoRows {
				return nil, err
			}
			if seen.Valid {
				project.LastRunnerSeenAt = &seen.Int64
			}
			if hostname.Valid && hostname.String != "" {
				project.LastRunnerHostname = &hostname.String
			}
			result = append(result, project)
		}
		result[at].Tasks = append(result[at].Tasks, TaskIssue{TaskID: task.ID, Title: task.Title, SourceProjectIdent: link.SourceProjectIdent, SourceTaskID: link.SourceTaskID, CreatedAt: task.CreatedAt, Reason: reason})
	}
	return result, nil
}
