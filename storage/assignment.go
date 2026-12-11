package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/nitecon/amux/fism"
	"github.com/nitecon/amux/identity/agent"
	"github.com/nitecon/amux/taskplatform"
)

// migrateAssignments adds the exact-session suppression recorded when an
// agent explicitly releases unchanged work. The migration is intentionally
// separate so the coordinator can run it as migration 9, after presence 8.
func migrateAssignments(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS assignment_releases(
	 task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
	 session_id TEXT NOT NULL,
	 instance_id TEXT NOT NULL,
	 PRIMARY KEY(task_id,session_id,instance_id)
	);
	CREATE TRIGGER IF NOT EXISTS assignment_explicit_release AFTER UPDATE ON tasks
	WHEN NEW.status='todo' AND OLD.status IN ('todo','in_progress')
	 AND NEW.owner_origin_json IS NULL AND NEW.owner_agent_id IS NULL
	 AND json_extract(OLD.owner_origin_json,'$.session_id')=
	     (SELECT json_extract(origin_json,'$.session_id') FROM task_mutation_context WHERE id=1)
	 AND json_extract(OLD.owner_origin_json,'$.instance_id')=
	     (SELECT json_extract(origin_json,'$.instance_id') FROM task_mutation_context WHERE id=1)
	BEGIN
	 INSERT OR IGNORE INTO assignment_releases(task_id,session_id,instance_id)
	 VALUES(NEW.id,json_extract(OLD.owner_origin_json,'$.session_id'),json_extract(OLD.owner_origin_json,'$.instance_id'));
	END;
	CREATE TRIGGER IF NOT EXISTS assignment_release_task_changed AFTER UPDATE ON tasks
	WHEN NEW.title IS NOT OLD.title OR NEW.description IS NOT OLD.description
	 OR NEW.details IS NOT OLD.details OR NEW.labels IS NOT OLD.labels
	 OR NEW.goal IS NOT OLD.goal OR NEW.routing_json IS NOT OLD.routing_json
	 OR NEW.rank IS NOT OLD.rank OR NEW.status IN ('done','cancelled','user_review')
	BEGIN DELETE FROM assignment_releases WHERE task_id=NEW.id; END;
	CREATE TRIGGER IF NOT EXISTS assignment_release_commented AFTER INSERT ON task_comments
	WHEN NOT (NEW.author='amux' AND NEW.author_type='system')
	BEGIN
	 DELETE FROM assignment_releases WHERE task_id=NEW.task_id
	  AND (session_id IS NOT json_extract(NEW.origin_json,'$.session_id')
	       OR instance_id IS NOT json_extract(NEW.origin_json,'$.instance_id'));
	END;
	INSERT OR IGNORE INTO amux_go_migrations(version) VALUES(9);`)
	return err
}

// migrateReviewAssignment persists the per-project ordinary/review turn. The
// migration coordinator owns ordering and invokes this after the review schema.
func migrateReviewAssignment(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS assignment_turns(
 project TEXT PRIMARY KEY,
 review_next INTEGER NOT NULL CHECK(review_next IN(0,1))
 );
 INSERT OR IGNORE INTO amux_go_migrations(version) VALUES(13);`)
	return err
}

type assignmentCandidate struct {
	presence AgentPresence
	origin   agent.Origin
}

// ReconcileAssignments refreshes presence first, then allocates at most one
// FIFO todo task to each explicitly opted-in idle session in one transaction.
func (s *Store) ReconcileAssignments(ctx context.Context, now time.Time) error {
	if err := s.ReconcilePresence(ctx, now); err != nil {
		return err
	}
	return s.taskMutation(ctx, nil, func(tx *sql.Tx, _ *agent.Origin) error {
		return allocateAssignments(ctx, tx, now.UnixMilli())
	})
}

func allocateAssignments(ctx context.Context, tx *sql.Tx, nowMS int64) error {
	return allocateAssignmentsWithOffers(ctx, tx, nowMS, nil, fism.Event{})
}

func allocateAssignmentsWithOffers(ctx context.Context, tx *sql.Tx, nowMS int64, registry *fism.Registry, cause fism.Event) error {
	enabled, err := pluginEnabled(ctx, tx, "assignment")
	if err != nil || !enabled {
		return err
	}
	candidates, err := assignmentReadyCandidates(ctx, tx, nowMS)
	if err != nil {
		return err
	}
	rand.Shuffle(len(candidates), func(i, j int) {
		candidates[i], candidates[j] = candidates[j], candidates[i]
	})

	ready := make(map[string]bool, len(candidates))
	for _, candidate := range candidates {
		ready[candidate.origin.SessionID] = true
	}
	for _, candidate := range candidates {
		origin := candidate.origin
		if !ready[origin.SessionID] {
			continue
		}
		var reviewNext bool
		if err := tx.QueryRowContext(ctx, "SELECT review_next FROM assignment_turns WHERE project=?", candidate.presence.ProjectIdent).Scan(&reviewNext); err != nil && err != sql.ErrNoRows {
			return err
		}
		queued, err := queuedAssignmentTasks(ctx, tx, candidate.presence.ProjectIdent, origin.SessionID, reviewNext)
		if err != nil {
			return err
		}
		for _, task := range queued {
			eligible, err := assignmentEligible(ctx, tx, task, candidate)
			if err != nil {
				return err
			}
			if !eligible {
				continue
			}
			isReview := isReviewAssignment(task)
			newTask := false
			if registry != nil {
				encodedTask, err := json.Marshal(task)
				if err != nil {
					return err
				}
				newTask, err = routerNewAssignment(ctx, tx, encodedTask)
				if err != nil {
					return err
				}
			}
			encoded, err := json.Marshal(origin)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "UPDATE task_mutation_context SET origin_json=? WHERE id=1", string(encoded)); err != nil {
				return err
			}
			// A task queued for this session names the instance it had then.
			if task.OwnerOrigin != nil && *task.OwnerOrigin != origin && sessionRouted(task) {
				generation := origin.InstanceID
				if candidate.presence.Generation != nil {
					generation = *candidate.presence.Generation
				}
				if err := commitTaskOwnerTransfer(ctx, tx, &task, &RegisteredTargetIdentity{Origin: origin, Generation: generation}, nowMS); err != nil {
					return err
				}
				task.OwnerOrigin = &origin
			}
			var claimed *Task
			if registry == nil {
				claimed, err = transitionActiveTask(ctx, tx, task.ProjectIdent, task.ID, "in_progress", &origin, TaskTransitionPolicy{})
			} else {
				claimed, err = reserveAssignment(ctx, tx, task, origin, encoded)
			}
			if err != nil {
				if errors.Is(err, ErrTaskUnsupported) || errors.Is(err, ErrTaskOwnership) || errors.Is(err, ErrTaskConflict) {
					continue
				}
				return fmt.Errorf("assign task %s: %w", task.ID, err)
			}
			ready[origin.SessionID] = false
			if _, err := tx.ExecContext(ctx, "INSERT OR REPLACE INTO assignment_turns(project,review_next) VALUES(?,?)", candidate.presence.ProjectIdent, !isReview); err != nil {
				return err
			}
			if registry != nil {
				const comment = "Automatically assigned by amux to an idle agent. Evaluate whether this task is still required. If a user decision is needed, claim it and ask with task_ask. Close obsolete work with a reason; otherwise start execution. Respect platform requirements."
				if _, err := insertTaskComment(ctx, tx, task.ID, "amux", "system", comment, nil, nil); err != nil {
					return err
				}
				claimed, err = readTask(ctx, tx, task.ProjectIdent, task.ID)
				if err != nil {
					return err
				}
				if err := createRouterAssignmentOffer(ctx, tx, registry, cause, claimed, origin, candidate.presence.Source, newTask); err != nil {
					return err
				}
			}
			break
		}
	}
	return explainWaitingTasks(ctx, tx)
}

// explainWaitingTasks comments once on each unowned queued task whose required
// OS no online agent in its project has, so the wait is visible on the task.
func explainWaitingTasks(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, "SELECT "+taskSelect+` FROM tasks t WHERE t.status='todo'
 AND t.owner_origin_json IS NULL AND t.owner_agent_id IS NULL AND t.labels LIKE '%"os:%'`)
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
		required, err := taskplatform.RequiredOS(task.Labels)
		if err != nil || required == "" {
			continue
		}
		var online bool
		var last sql.NullString
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM amux_presence_agents WHERE project_ident=? AND state!='gone' AND os=?),
 (SELECT content FROM task_comments WHERE task_id=? ORDER BY created_at DESC,id DESC LIMIT 1)`, task.ProjectIdent, required, task.ID).Scan(&online, &last); err != nil {
			return err
		}
		note := fmt.Sprintf("Waiting unassigned: this task requires a %s host and no %s agent is online for the project.", required, required)
		if online || last.String == note {
			continue
		}
		if _, err := insertTaskComment(ctx, tx, task.ID, "amux", "system", note, nil, nil); err != nil {
			return err
		}
	}
	return nil
}

func reserveAssignment(ctx context.Context, tx *sql.Tx, task Task, owner agent.Origin, ownerJSON []byte) (*Task, error) {
	if err := ordinaryWorkflowTask(ctx, tx, &task); err != nil {
		return nil, err
	}
	if err := ensureReviewer(ctx, tx, &task, &owner); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE tasks SET owner_agent_id=?,owner_origin_json=?,updated_at=? WHERE id=?`,
		owner.SessionID, string(ownerJSON), time.Now().UnixMilli(), task.ID); err != nil {
		return nil, err
	}
	return readTask(ctx, tx, task.ProjectIdent, task.ID)
}

func assignmentReadyCandidates(ctx context.Context, q queryer, observed int64) ([]assignmentCandidate, error) {
	projects, err := readProjectIdents(ctx, q)
	if err != nil {
		return nil, err
	}
	presenceRows, observed, err := livePresenceSnapshot(ctx, q, observed)
	if err != nil {
		return nil, err
	}
	refused, err := reconcileRouterAssignmentRefusals(ctx, q, presenceRows)
	if err != nil {
		return nil, err
	}
	disabled, err := disabledProviders(ctx, q)
	if err != nil {
		return nil, err
	}
	busy := make(map[string]bool)
	rows, err := q.QueryContext(ctx, `SELECT DISTINCT json_extract(owner_origin_json,'$.session_id') FROM tasks
 WHERE (status IN ('in_progress','stalled') OR (status='todo' AND EXISTS(SELECT 1 FROM assignment_offers o WHERE o.task_id=tasks.id))) AND owner_origin_json IS NOT NULL
 UNION SELECT session_id FROM amux_fleet_threads`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var session string
		if err := rows.Scan(&session); err != nil {
			rows.Close()
			return nil, err
		}
		busy[session] = true
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	candidates := make([]assignmentCandidate, 0)
	seenSessions := make(map[string]bool)
	byProject := make(map[string][]AgentPresence)
	for _, presence := range presenceRows {
		byProject[presence.ProjectIdent] = append(byProject[presence.ProjectIdent], presence)
	}
	for _, project := range projects {
		for _, presence := range byProject[project] {
			if presence.ProjectIdent != project || presence.State == "gone" {
				continue
			}
			origin, err := agent.NormalizeOrigin(&presence.Origin)
			if err != nil {
				continue
			}
			if !presence.AutoAssign || presence.ProjectIdent != project || presence.Source == "" ||
				presence.State != "idle" || presence.Busy || presence.Draft || presence.LastActivityAt == nil ||
				observed-presence.SeenAt >= presenceGoneAfter ||
				busy[origin.SessionID] || refused[origin.SessionID] || seenSessions[origin.SessionID] ||
				disabled[origin.Provider] {
				continue
			}
			seenSessions[origin.SessionID] = true
			candidates = append(candidates, assignmentCandidate{presence: presence, origin: *origin})
		}
	}
	return candidates, nil
}

func readProjectIdents(ctx context.Context, q queryer) ([]string, error) {
	rows, err := q.QueryContext(ctx, "SELECT ident FROM projects WHERE archived_at IS NULL ORDER BY ident")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []string{}
	for rows.Next() {
		var project string
		if err := rows.Scan(&project); err != nil {
			return nil, err
		}
		result = append(result, project)
	}
	return result, rows.Err()
}

func queuedAssignmentTasks(ctx context.Context, q queryer, project, session string, reviewNext bool) ([]Task, error) {
	rows, err := q.QueryContext(ctx, "SELECT "+taskSelect+` FROM tasks t
		LEFT JOIN amux_review_rework r ON r.source_task_id=t.id
		WHERE t.project_ident=? AND t.status='todo'
		ORDER BY CASE
			WHEN json_extract(t.owner_origin_json,'$.session_id')=? THEN 0
			WHEN r.session_id=? THEN 0
			WHEN ? AND EXISTS(SELECT 1 FROM json_each(CASE WHEN json_valid(t.labels) THEN t.labels ELSE '[]' END) WHERE value='task-review') THEN 1
			ELSE 2
		END,t.created_at,t.id`, project, session, session, reviewNext)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []Task{}
	for rows.Next() {
		task, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, *task)
	}
	return result, rows.Err()
}

func assignmentEligible(ctx context.Context, q queryer, task Task, candidate assignmentCandidate) (bool, error) {
	if task.Status != "todo" ||
		(task.OwnerAgentID != nil && task.OwnerOrigin == nil) ||
		task.Routing == nil || !json.Valid(task.Routing) {
		return false, nil
	}
	if task.Kind == "delegated" || task.DelegatedToTaskID != nil {
		ready, err := taskDelegationReady(ctx, q, task.ProjectIdent, task.ID)
		if err != nil || !ready {
			return false, err
		}
	}
	var routing struct {
		Mode   string                    `json:"mode"`
		Target *RegisteredTargetIdentity `json:"target"`
	}
	if err := json.Unmarshal(task.Routing, &routing); err != nil {
		return false, nil
	}
	switch routing.Mode {
	case "auto":
	case "session":
		// A queued reservation follows its session: pool workers take a new
		// instance after every run, so the instance named at queue time is gone
		// by the time the session is free.
		if routing.Target == nil || routing.Target.Origin.SessionID != candidate.origin.SessionID {
			return false, nil
		}
	default:
		return false, nil
	}
	if task.Goal != nil && (candidate.presence.Goal == nil || *candidate.presence.Goal != *task.Goal) {
		return false, nil
	}
	if !taskplatform.Matches(task.Labels, candidate.origin.OS) {
		return false, nil
	}
	// Automatic assignment waits for a preferred reviewer that is online. An
	// excluded session reviews only when it is the project's sole session, and a
	// wrong-provider session only when no preferred reviewer is online.
	rank, err := reviewRank(ctx, q, &task, candidate.origin)
	if err != nil {
		return false, err
	}
	if rank != (reviewPreference{}) {
		if !candidate.presence.ReviewContextClear {
			return false, nil
		}
		others, err := otherLiveSessions(ctx, q, candidate.presence.ProjectIdent, candidate.origin.SessionID)
		if err != nil {
			return false, err
		}
		if rank.Contributor && len(others) > 0 {
			return false, nil
		}
		for _, other := range others {
			peer, err := reviewRank(ctx, q, &task, other)
			if err != nil || peer == (reviewPreference{}) {
				return false, err
			}
		}
	}
	if task.OwnerOrigin != nil && task.OwnerOrigin.SessionID != candidate.origin.SessionID {
		return false, nil
	}
	if task.Handoff != nil && task.Handoff.Forced {
		var sameAgent bool
		if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM amux_agent_sessions previous
 JOIN amux_agent_sessions current ON current.agent_id=previous.agent_id
 WHERE previous.session_id=? AND current.session_id=?)`, task.Handoff.Previous.SessionID, candidate.origin.SessionID).Scan(&sameAgent); err != nil || sameAgent {
			return false, err
		}
	}
	var reworkSession sql.NullString
	err = q.QueryRowContext(ctx, `SELECT session_id FROM amux_review_rework WHERE source_task_id=?`, task.ID).Scan(&reworkSession)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if reworkSession.Valid && reworkSession.String != candidate.origin.SessionID {
		if !task.MergePending {
			return false, nil
		}
		peers, err := assignmentReadyCandidates(ctx, q, time.Now().UnixMilli())
		if err != nil {
			return false, err
		}
		for _, peer := range peers {
			if peer.origin.SessionID == reworkSession.String {
				eligible, err := assignmentEligible(ctx, q, task, peer)
				if err != nil || eligible {
					return false, err
				}
			}
		}
	}
	excluded, err := releaseExcludes(ctx, q, task, candidate.origin)
	return !excluded, err
}

// releaseExcludes reports whether an explicit release keeps a task away from
// an execution. The releasing execution is always excluded. Its session, which
// takes a new instance after every pool run, is excluded while another session
// is online. Other sessions on the releasing host are excluded while a session
// on another host is online, because the usual reason is something the host
// lacks. A review or evaluation also honors releases of the task it reviews.
func releaseExcludes(ctx context.Context, q queryer, task Task, origin agent.Origin) (bool, error) {
	source := task.ID
	for _, label := range task.Labels {
		if strings.HasPrefix(label, "review-of:") {
			source = strings.TrimPrefix(label, "review-of:")
			break
		}
	}
	var exact bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM assignment_releases WHERE task_id=? AND session_id=? AND instance_id=?)
 OR EXISTS(SELECT 1 FROM task_recovery_sessions WHERE task_id=? AND session_id=?)`,
		task.ID, origin.SessionID, origin.InstanceID, task.ID, origin.SessionID).Scan(&exact); err != nil || exact {
		return exact, err
	}
	// Recovery from a silent execution says nothing about its host.
	rows, err := q.QueryContext(ctx, `SELECT r.session_id FROM assignment_releases r WHERE r.task_id IN (?,?)
 AND NOT EXISTS(SELECT 1 FROM task_recovery_sessions s WHERE s.task_id=r.task_id AND s.session_id=r.session_id)`, task.ID, source)
	if err != nil {
		return false, err
	}
	released := map[string]bool{}
	for rows.Next() {
		var session string
		if err := rows.Scan(&session); err != nil {
			rows.Close()
			return false, err
		}
		released[session] = true
	}
	if err := rows.Close(); err != nil || len(released) == 0 {
		return false, err
	}
	rows, err = q.QueryContext(ctx, `SELECT a.session_id,lower(COALESCE(NULLIF(a.hostname,''),NULLIF(s.hostname,''),'')),MAX(a.state!='gone')
 FROM amux_presence_agents a LEFT JOIN amux_presence_sources s ON s.source=a.source WHERE a.project_ident=? GROUP BY 1,2`, task.ProjectIdent)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	hosts, live := map[string]string{}, map[string]bool{}
	for rows.Next() {
		var session, host string
		var online bool
		if err := rows.Scan(&session, &host, &online); err != nil {
			return false, err
		}
		if host != "" {
			hosts[session] = host
		}
		live[session] = live[session] || online
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	releasedHosts := map[string]bool{}
	for session := range released {
		if host := hosts[session]; host != "" {
			releasedHosts[host] = true
		}
	}
	sameHost := releasedHosts[hosts[origin.SessionID]]
	if !released[origin.SessionID] && !sameHost {
		return false, nil
	}
	for session, online := range live {
		if !online || session == origin.SessionID {
			continue
		}
		// The releasing session yields to anyone; its host only to another host.
		if released[origin.SessionID] || (!released[session] && !releasedHosts[hosts[session]]) {
			return true, nil
		}
	}
	return false, nil
}

// otherLiveSessions lists the project's sessions, other than the given one,
// that presence has not marked gone.
func otherLiveSessions(ctx context.Context, q queryer, project, session string) ([]agent.Origin, error) {
	rows, err := q.QueryContext(ctx, `SELECT DISTINCT session_id,provider FROM amux_presence_agents
		WHERE project_ident=? AND state!='gone' AND session_id!=?`, project, session)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var others []agent.Origin
	for rows.Next() {
		var other agent.Origin
		if err := rows.Scan(&other.SessionID, &other.Provider); err != nil {
			return nil, err
		}
		others = append(others, other)
	}
	return others, rows.Err()
}

func sessionRouted(task Task) bool {
	var routing TaskRouting
	return json.Unmarshal(task.Routing, &routing) == nil && routing.Mode == "session"
}

func isReviewAssignment(task Task) bool {
	return hasLabel(task.Labels, "task-review")
}
