package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/nitecon/amux/identity/agent"
	"github.com/nitecon/amux/taskplatform"
)

// An agent that releases work it had started leaves these labels on the task.
// They outlive the task's later states, so reviews, evaluation and integration
// stay away from the same session and machine until a user lifts them.
const (
	releasedByLabel   = "released-by:"
	releasedHostLabel = "released-host:"
)

// hostEligibility is the one decision, shared by automatic assignment, claim,
// human assignment, handoff, recovery and resume, on whether an execution's
// host can take a task. It returns an empty reason when it can. Explicit
// choices by a person or by the claiming agent pass honorReleases=false: they
// still need the required OS but may override an earlier release.
func hostEligibility(ctx context.Context, q queryer, task *Task, origin agent.Origin, honorReleases bool) (string, error) {
	required, err := taskplatform.RequiredOS(task.Labels)
	if err != nil {
		return "the task has invalid os: labels", nil
	}
	if required != "" && required != origin.OS {
		return fmt.Sprintf("the task requires a %s host", required), nil
	}
	if !honorReleases {
		return "", nil
	}
	released, err := releaseLabels(ctx, q, task)
	if err != nil || len(released) == 0 {
		return "", err
	}
	if hasLabel(released, releasedByLabel+origin.SessionID) {
		return "this session released the task", nil
	}
	host, err := sessionHost(ctx, q, task.ProjectIdent, origin.SessionID)
	if err != nil {
		return "", err
	}
	if host != "" && hasLabel(released, releasedHostLabel+host) {
		return fmt.Sprintf("host %s released the task", host), nil
	}
	return "", nil
}

// releaseLabels returns the release labels on a task and, for a review or
// evaluation, on the task it reviews.
func releaseLabels(ctx context.Context, q queryer, task *Task) ([]string, error) {
	labels := append([]string(nil), task.Labels...)
	for _, label := range task.Labels {
		if !strings.HasPrefix(label, "review-of:") {
			continue
		}
		var raw sql.NullString
		err := q.QueryRowContext(ctx, "SELECT labels FROM tasks WHERE id=?", strings.TrimPrefix(label, "review-of:")).Scan(&raw)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		var source []string
		if raw.Valid && json.Unmarshal([]byte(raw.String), &source) == nil {
			labels = append(labels, source...)
		}
		break
	}
	var released []string
	for _, label := range labels {
		if isReleaseLabel(label) && !hasLabel(released, label) {
			released = append(released, label)
		}
	}
	sort.Strings(released)
	return released, nil
}

func isReleaseLabel(label string) bool {
	return strings.HasPrefix(label, releasedByLabel) || strings.HasPrefix(label, releasedHostLabel)
}

func withoutReleaseLabels(labels []string) []string {
	kept := make([]string, 0, len(labels))
	for _, label := range labels {
		if !isReleaseLabel(label) {
			kept = append(kept, label)
		}
	}
	return kept
}

// sessionHost is the lower-cased hostname presence last reported for a session.
func sessionHost(ctx context.Context, q queryer, project, session string) (string, error) {
	var host sql.NullString
	err := q.QueryRowContext(ctx, `SELECT lower(COALESCE(NULLIF(a.hostname,''),NULLIF(s.hostname,''),''))
 FROM amux_presence_agents a LEFT JOIN amux_presence_sources s ON s.source=a.source
 WHERE a.project_ident=? AND a.session_id=? ORDER BY a.seen_at DESC LIMIT 1`, project, session).Scan(&host)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return host.String, err
}

// markTaskReleased records which session and machine gave started work back.
func markTaskReleased(ctx context.Context, tx *sql.Tx, task *Task, actor agent.Origin) error {
	labels := append([]string(nil), task.Labels...)
	add := func(label string) {
		if !hasLabel(labels, label) {
			labels = append(labels, label)
		}
	}
	add(releasedByLabel + actor.SessionID)
	host, err := sessionHost(ctx, tx, task.ProjectIdent, actor.SessionID)
	if err != nil {
		return err
	}
	if host != "" {
		add(releasedHostLabel + host)
	}
	if len(labels) == len(task.Labels) {
		return nil
	}
	raw, err := json.Marshal(labels)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE tasks SET labels=? WHERE id=?", string(raw), task.ID)
	task.Labels = labels
	return err
}

// clearTaskReleases lifts release exclusions when a user answers on the task.
func clearTaskReleases(ctx context.Context, tx *sql.Tx, task *Task) error {
	kept := withoutReleaseLabels(task.Labels)
	if len(kept) == len(task.Labels) {
		return nil
	}
	raw, err := json.Marshal(kept)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE tasks SET labels=? WHERE id=?", string(raw), task.ID)
	task.Labels = kept
	return err
}

// explainWaitingTasks comments once on each unowned queued task that a
// required OS or an earlier release keeps from some or all online agents, so
// the wait is visible on the task.
func explainWaitingTasks(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, "SELECT "+taskSelect+` FROM tasks t WHERE t.status='todo'
 AND t.owner_origin_json IS NULL AND t.owner_agent_id IS NULL
 AND (t.labels LIKE '%"os:%' OR t.labels LIKE '%"released-%' OR t.labels LIKE '%"review-of:%')`)
	if err != nil {
		return err
	}
	var waiting []*Task
	for rows.Next() {
		task, err := scanTask(rows)
		if err != nil {
			rows.Close()
			return err
		}
		waiting = append(waiting, task)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, task := range waiting {
		required, osErr := taskplatform.RequiredOS(task.Labels)
		released, err := releaseLabels(ctx, tx, task)
		if err != nil {
			return err
		}
		if osErr != nil || (required == "" && len(released) == 0) {
			continue
		}
		online, err := tx.QueryContext(ctx, `SELECT DISTINCT session_id,instance_id,provider,os FROM amux_presence_agents
 WHERE project_ident=? AND state!='gone'`, task.ProjectIdent)
		if err != nil {
			return err
		}
		var origins []agent.Origin
		for online.Next() {
			var origin agent.Origin
			if err := online.Scan(&origin.SessionID, &origin.InstanceID, &origin.Provider, &origin.OS); err != nil {
				online.Close()
				return err
			}
			origins = append(origins, origin)
		}
		if err := online.Close(); err != nil {
			return err
		}
		eligible := false
		for _, origin := range origins {
			reason, err := hostEligibility(ctx, tx, task, origin, true)
			if err != nil {
				return err
			}
			eligible = eligible || reason == ""
		}
		if eligible && len(released) == 0 {
			continue
		}
		var reasons []string
		if required != "" {
			reasons = append(reasons, fmt.Sprintf("it requires a %s host", required))
		}
		for _, label := range released {
			if host, ok := strings.CutPrefix(label, releasedHostLabel); ok {
				reasons = append(reasons, fmt.Sprintf("host %s released it", host))
			} else {
				reasons = append(reasons, fmt.Sprintf("session %s released it", strings.TrimPrefix(label, releasedByLabel)))
			}
		}
		note := "Waiting unassigned for another agent: " + strings.Join(reasons, "; ") + "."
		if !eligible {
			note = "Waiting unassigned: " + strings.Join(reasons, "; ") + ". No eligible agent is online for the project."
		}
		if len(released) > 0 {
			note += " A user comment on the released task lifts the release."
		}
		var last sql.NullString
		if err := tx.QueryRowContext(ctx, "SELECT content FROM task_comments WHERE task_id=? ORDER BY created_at DESC,id DESC LIMIT 1", task.ID).Scan(&last); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if last.String == note {
			continue
		}
		if _, err := insertTaskComment(ctx, tx, task.ID, "amux", "system", note, nil, nil); err != nil {
			return err
		}
	}
	return nil
}
