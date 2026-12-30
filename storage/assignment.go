package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"sort"
	"time"

	"github.com/nitecon/amux/fism"
	"github.com/nitecon/amux/tasks/platform"
	"github.com/nitecon/amux/worker/identity/agent"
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
	if err := releaseIneligibleReviewOffers(ctx, tx, nowMS); err != nil {
		return err
	}
	var requestedTask string
	if cause.ID == "task.commented" {
		var payload struct {
			Comment TaskComment `json:"comment"`
		}
		if err := json.Unmarshal(cause.Payload, &payload); err != nil {
			return err
		}
		if payload.Comment.AuthorType != "user" && payload.Comment.Author != "agent-gateway" {
			return nil
		}
		requestedTask = payload.Comment.TaskID
		if requestedTask == "" {
			return nil
		}
	}
	candidates, peers, err := assignmentReadyCandidates(ctx, tx, nowMS)
	if err != nil {
		return err
	}
	policy, err := readMachinePolicy(ctx, tx)
	if err != nil {
		return err
	}
	// Machines of equal rank take turns at random; a better rank goes first.
	rand.Shuffle(len(candidates), func(i, j int) {
		candidates[i], candidates[j] = candidates[j], candidates[i]
	})
	sort.SliceStable(candidates, func(i, j int) bool {
		return policy.rank(candidates[i].presence.Hostname) < policy.rank(candidates[j].presence.Hostname)
	})

	ready := make(map[string]bool, len(candidates))
	for _, candidate := range candidates {
		ready[candidate.origin.SessionID] = true
	}
	for _, candidate := range candidates {
		origin := candidate.origin
		if !ready[origin.SessionID] || policy.free(candidate.presence.Hostname) == 0 {
			continue
		}
		var reviewNext bool
		if err := tx.QueryRowContext(ctx, "SELECT review_next FROM assignment_turns WHERE project=?", candidate.presence.ProjectIdent).Scan(&reviewNext); err != nil && err != sql.ErrNoRows {
			return err
		}
		queued, err := queuedAssignmentTasks(ctx, tx, candidate.presence.ProjectIdent, reviewNext, requestedTask)
		if err != nil {
			return err
		}
		for _, task := range queued {
			// A queued task with an unanswered question stays with its owner until
			// the answer arrives. Offering it again each pass only repeats the offer.
			if task.WaitingOnUser {
				continue
			}
			eligible, err := assignmentEligible(ctx, tx, task, candidate)
			if err != nil {
				return err
			}
			if !eligible {
				continue
			}
			bound, err := taskSessionBoundElsewhere(ctx, tx, task.ID, origin.SessionID, false)
			if err != nil {
				return err
			}
			if bound {
				continue
			}
			deferred, err := assignmentDeferred(ctx, tx, task, candidate, peers, policy)
			if err != nil {
				return err
			}
			if deferred && requestedTask == "" {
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
			var claimed *Task
			if registry == nil {
				claimed, err = transitionActiveTask(ctx, tx, task.ProjectIdent, task.ID, "in_progress", &origin, TaskTransitionPolicy{automaticAssignment: true})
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
			policy.running[machineKey(candidate.presence.Hostname)]++
			if _, err := tx.ExecContext(ctx, "INSERT OR REPLACE INTO assignment_turns(project,review_next) VALUES(?,?)", candidate.presence.ProjectIdent, !isReview); err != nil {
				return err
			}
			if registry != nil {
				comment := "Automatically assigned by amux to an idle agent. Evaluate whether this task is still required. Decide what you can yourself and settle open points with the project's agents; ask the user with task_ask only as a last resort. Close obsolete work with a reason; otherwise start execution. Respect platform requirements."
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
	return nil
}

// Recheck reservations before computing busy sessions. Review policy can change
// after an offer, but reviews that have already started retain their owner.
func releaseIneligibleReviewOffers(ctx context.Context, tx *sql.Tx, nowMS int64) error {
	rows, err := tx.QueryContext(ctx, "SELECT "+taskSelect+` FROM tasks t
		WHERE t.status='todo' AND t.owner_origin_json IS NOT NULL
		AND EXISTS(SELECT 1 FROM json_each(CASE WHEN json_valid(t.labels) THEN t.labels ELSE '[]' END) WHERE value='task-review')`)
	if err != nil {
		return err
	}
	var tasks []*Task
	for rows.Next() {
		task, err := scanTask(rows)
		if err != nil {
			rows.Close()
			return err
		}
		tasks = append(tasks, task)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, task := range tasks {
		if err := ensureReviewer(ctx, tx, task, task.OwnerOrigin); err != nil {
			if !errors.Is(err, ErrTaskConflict) {
				return err
			}
			// The task update also removes its stale assignment offer.
			if _, err := tx.ExecContext(ctx, `UPDATE tasks SET owner_agent_id=NULL,owner_origin_json=NULL,started_at=NULL,updated_at=?
				WHERE id=? AND status='todo'`, nowMS, task.ID); err != nil {
				return err
			}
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

// assignmentReadyCandidates returns the idle sessions that may take a task now
// and, as peers, every live opted-in task session whether idle or not.
func assignmentReadyCandidates(ctx context.Context, q queryer, observed int64) ([]assignmentCandidate, []assignmentCandidate, error) {
	projects, err := readProjectIdents(ctx, q)
	if err != nil {
		return nil, nil, err
	}
	presenceRows, observed, err := livePresenceSnapshot(ctx, q, observed)
	if err != nil {
		return nil, nil, err
	}
	refused, err := reconcileRouterAssignmentRefusals(ctx, q, presenceRows)
	if err != nil {
		return nil, nil, err
	}
	disabled, err := disabledProviders(ctx, q)
	if err != nil {
		return nil, nil, err
	}
	busy, err := sessionSet(ctx, q, `SELECT DISTINCT json_extract(owner_origin_json,'$.session_id') FROM tasks WHERE `+busyTaskCondition)
	if err != nil {
		return nil, nil, err
	}
	chat, err := sessionSet(ctx, q, `SELECT s.session_id FROM amux_agent_sessions s JOIN amux_agents a ON a.id=s.agent_id WHERE a.chat=1`)
	if err != nil {
		return nil, nil, err
	}
	candidates := make([]assignmentCandidate, 0)
	peers := make([]assignmentCandidate, 0)
	seenSessions := make(map[string]bool)
	byProject := make(map[string][]AgentPresence)
	for _, presence := range presenceRows {
		byProject[presence.ProjectIdent] = append(byProject[presence.ProjectIdent], presence)
	}
	for _, project := range projects {
		for _, presence := range byProject[project] {
			if presence.State == "gone" {
				continue
			}
			origin, err := agent.NormalizeOrigin(&presence.Origin)
			if err != nil {
				continue
			}
			if !presence.AutoAssign || presence.Source == "" || observed-presence.SeenAt >= presenceGoneAfter ||
				chat[origin.SessionID] || refused[origin.SessionID] || disabled[origin.Provider] {
				continue
			}
			candidate := assignmentCandidate{presence: presence, origin: *origin}
			peers = append(peers, candidate)
			if presence.State != "idle" || presence.Busy || presence.Draft || presence.LastActivityAt == nil ||
				busy[origin.SessionID] || seenSessions[origin.SessionID] {
				continue
			}
			seenSessions[origin.SessionID] = true
			candidates = append(candidates, candidate)
		}
	}
	return candidates, peers, nil
}

func sessionSet(ctx context.Context, q queryer, query string) (map[string]bool, error) {
	rows, err := q.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	sessions := make(map[string]bool)
	for rows.Next() {
		var session sql.NullString
		if err := rows.Scan(&session); err != nil {
			return nil, err
		}
		sessions[session.String] = true
	}
	return sessions, rows.Err()
}

// assignmentDeferred reports whether the task should wait for a better-ranked
// machine: one with free task agent capacity and a live task session that is
// eligible for this task. That session may be busy, because its machine
// offers a new idle session as soon as the previous one starts work. Sessions
// that can never take the task do not hold it back.
func assignmentDeferred(ctx context.Context, q queryer, task Task, candidate assignmentCandidate, peers []assignmentCandidate, policy machinePolicy) (bool, error) {
	rank := policy.rank(candidate.presence.Hostname)
	for _, peer := range peers {
		if peer.presence.ProjectIdent != task.ProjectIdent || policy.rank(peer.presence.Hostname) >= rank || policy.free(peer.presence.Hostname) == 0 {
			continue
		}
		eligible, err := assignmentEligible(ctx, q, task, peer)
		if err != nil || eligible {
			return eligible, err
		}
	}
	return false, nil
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

func queuedAssignmentTasks(ctx context.Context, q queryer, project string, reviewNext bool, requestedTask string) ([]Task, error) {
	if requestedTask != "" {
		task, err := readTask(ctx, q, project, requestedTask)
		if err != nil || task == nil || task.Status != "todo" {
			return nil, err
		}
		return []Task{*task}, nil
	}
	rows, err := q.QueryContext(ctx, "SELECT "+taskSelect+` FROM tasks t
		WHERE t.project_ident=? AND t.status='todo'
		ORDER BY CASE
			WHEN ? AND EXISTS(SELECT 1 FROM json_each(CASE WHEN json_valid(t.labels) THEN t.labels ELSE '[]' END) WHERE value='task-review') THEN 1
			ELSE 2
		END,t.created_at,t.id`, project, reviewNext)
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
	if err := requireCurrentTaskExecution(ctx, q, &task, &candidate.origin); err != nil {
		if errors.Is(err, ErrTaskOwnership) {
			return false, nil
		}
		return false, err
	}
	if hasLabel(task.Labels, "review-declined:"+candidate.origin.SessionID) {
		return false, nil
	}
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
		Mode            string                    `json:"mode"`
		Target          *RegisteredTargetIdentity `json:"target"`
		RequireCheckout bool                      `json:"require_checkout"`
	}
	if err := json.Unmarshal(task.Routing, &routing); err != nil {
		return false, nil
	}
	// The machine a schedule names holds for every route, also after an explicit
	// assignment or a reservation on that machine.
	if !onRoutedMachine(task.Routing, candidate.presence.Hostname) {
		return false, nil
	}
	if routing.RequireCheckout {
		var local bool
		err := q.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM "+goMachineCheckoutsTable+" WHERE project_ident=? AND lower(trim(hostname))=? AND unavailable=0)", task.ProjectIdent, machineKey(candidate.presence.Hostname)).Scan(&local)
		if err != nil || !local {
			return false, err
		}
	}
	switch routing.Mode {
	case "auto":
	case "session":
		if routing.Target == nil || routing.Target.Origin != candidate.origin {
			return false, nil
		}
	case "machine":
		matches, err := matchesTaskMachineRoute(ctx, q, task, &candidate.origin)
		if err != nil || !matches {
			return false, err
		}
	default:
		return false, nil
	}
	if task.Goal != nil && (candidate.presence.Goal == nil || *candidate.presence.Goal != *task.Goal) {
		return false, nil
	}
	if !platform.Matches(task.Labels, candidate.origin.OS) {
		return false, nil
	}
	if err := ensureReviewer(ctx, q, &task, &candidate.origin); err != nil {
		if errors.Is(err, ErrTaskConflict) {
			return false, nil
		}
		return false, err
	}
	if task.OwnerOrigin != nil && (task.OwnerOrigin.SessionID != candidate.origin.SessionID || task.OwnerOrigin.InstanceID != candidate.origin.InstanceID) {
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
	var released bool
	if err := q.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM assignment_releases WHERE task_id=? AND session_id=?) OR EXISTS(SELECT 1 FROM task_recovery_sessions WHERE task_id=? AND session_id=?)", task.ID, candidate.origin.SessionID, task.ID, candidate.origin.SessionID).Scan(&released); err != nil {
		return false, err
	}
	return !released, nil
}

func isReviewAssignment(task Task) bool {
	return hasLabel(task.Labels, "task-review")
}
