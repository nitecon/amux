package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/eventbus"
	"github.com/nitecon/amux/fism"
	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/worker/identity/agent"
)

const taskQuietMS int64 = 5 * 60_000

// ReconcileRouterProgress tracks exact-execution activity, rather than a busy
// flag or client heartbeat. Pings and their durable counters commit together.
func (s *Store) ReconcileRouterProgress(ctx context.Context, registry *fism.Registry, event fism.Event) error {
	if event.ID != "clock.tick" || event.Version != 1 || !canonicalUUID(event.UID) {
		return fmt.Errorf("task progress requires a clock.tick v1 event")
	}
	var ownershipChanged bool
	err := s.taskMutation(ctx, nil, func(tx *sql.Tx, _ *agent.Origin) error {
		enabled, err := pluginEnabled(ctx, tx, "reclaim")
		if err != nil || !enabled {
			return err
		}
		agents, now, err := livePresenceSnapshot(ctx, tx, event.EmittedAt)
		if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, "SELECT "+taskSelect+" FROM tasks t WHERE t.status IN ('in_progress','stalled') OR (t.status='todo' AND (t.owner_origin_json IS NOT NULL OR t.owner_agent_id IS NOT NULL))")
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
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		for _, task := range tasks {
			owner, originErr := agent.NormalizeOrigin(task.OwnerOrigin)
			nativeOwner := originErr == nil && owner != nil
			if !nativeOwner {
				owner = task.OwnerOrigin
				if owner == nil {
					owner = &agent.Origin{}
					if task.OwnerAgentID != nil {
						owner.SessionID = *task.OwnerAgentID
					}
				}
			}
			if err := ensureTaskNotManagedDispatch(ctx, tx, task.ID); err != nil {
				if errors.Is(err, ErrTaskConflict) {
					continue
				}
				return err
			}
			// A queued delegated task waits on its target, not on an agent. Holding it
			// for one would only hand it from agent to agent, and none can start it.
			if task.Status == "todo" && task.Kind == "delegated" && !task.DelegationReady {
				if err := releaseWaitingDelegation(ctx, tx, task); err != nil {
					return err
				}
				ownershipChanged = true
				continue
			}
			if parked, err := parkBlockedReview(ctx, tx, task); err != nil {
				return err
			} else if parked {
				ownershipChanged = true
				continue
			}
			ownerJSON, err := json.Marshal(owner)
			if err != nil {
				return err
			}
			last := task.UpdatedAt
			// Server receipt time is authoritative. Only events from this exact
			// execution count; old conversations and replayed events cannot renew it.
			var providerAt int64
			if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(e.created_at),0)
			 FROM amux_thread_events e JOIN amux_threads c ON c.id=e.conversation_id
			 WHERE c.project_ident=? AND c.task_id=? AND json_extract(c.owner_json,'$.session_id')=?
			 AND e.instance_id=? AND json_extract(e.event_json,'$.kind') NOT IN ('user_message','session_ready','closed','owner_handoff','local_error','state')`,
				task.ProjectIdent, task.ID, owner.SessionID, owner.InstanceID).Scan(&providerAt); err != nil {
				return err
			}
			var taskActionAt int64
			if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(created_at),0) FROM task_events
 WHERE project_ident=? AND json_valid(task_json) AND json_valid(origin_json) AND kind NOT IN ('task_created','task_assigned')
 AND json_extract(task_json,'$.id')=? AND json_extract(origin_json,'$.session_id')=?
 AND json_extract(origin_json,'$.instance_id')=?
 AND json_extract(origin_json,'$.provider')=? AND json_extract(origin_json,'$.os')=?`,
				task.ProjectIdent, task.ID, owner.SessionID, owner.InstanceID, owner.Provider, owner.OS).Scan(&taskActionAt); err != nil {
				return err
			}
			// A declared CI wait pauses every recovery below, including the answered-question requeue.
			ciWaiting, err := ciWaitActive(ctx, tx, task, string(ownerJSON), owner.SessionID, agents, now)
			if err != nil {
				return err
			}
			if nativeOwner && !task.WaitingOnUser && !ciWaiting {
				var answered int64
				if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(q.answered_at),0)
 FROM task_questions q LEFT JOIN amux_thread_commands c ON c.conversation_id=q.task_id AND c.id=q.answer_comment_id
 WHERE q.task_id=? AND q.answer_comment_id IS NOT NULL AND json_extract(q.origin_json,'$.session_id')=? AND q.answered_at>=COALESCE(?,0)
 AND (c.state='queued' OR (c.id IS NULL AND q.answered_at>=?))`, task.ID, owner.SessionID, task.StartedAt, max(providerAt, taskActionAt)).Scan(&answered); err != nil {
					return err
				}
				if answered != 0 {
					online, busy := false, false
					for _, peer := range agents {
						if peer.ProjectIdent == task.ProjectIdent && peer.Origin.SessionID == owner.SessionID {
							online = true
							busy = peer.Busy || peer.Draft
							break
						}
					}
					if !online || now-answered >= 3*taskQuietMS {
						if err := requeueStalledTask(ctx, tx, task, *owner, nil, now, "The answer is available. The previous owner is offline or did not resume within the recovery window."); err != nil {
							return err
						}
						ownershipChanged = true
						continue
					}
					if busy {
						continue
					}
				}
			}
			var previousOwner string
			var previousActivity, pingAt, pausedAt int64
			var pings int
			err = tx.QueryRowContext(ctx, "SELECT owner_json,activity_at,ping_count,ping_at,paused_at FROM task_progress WHERE task_id=?", task.ID).Scan(&previousOwner, &previousActivity, &pings, &pingAt, &pausedAt)
			if err != nil && err != sql.ErrNoRows {
				return err
			}
			if previousOwner == string(ownerJSON) {
				last = previousActivity
			} else {
				pings, pingAt, pausedAt = 0, 0, 0
			}
			if action := min(now, max(providerAt, taskActionAt)); action > last {
				last, pings, pingAt = action, 0, 0
			}
			last = min(now, last)
			waiting := task.WaitingOnUser || task.CheckoutBlock != nil || ciWaiting
			if waiting && pausedAt == 0 {
				pausedAt = now
			} else if !waiting && pausedAt != 0 {
				delta := max(int64(0), now-pausedAt)
				last = min(now, last+delta)
				if pingAt != 0 {
					pingAt = min(now, pingAt+delta)
				}
				pausedAt = 0
			}
			if waiting || now-last < taskQuietMS {
				if task.Status == "stalled" {
					if _, err := tx.ExecContext(ctx, "UPDATE tasks SET status='in_progress' WHERE id=?", task.ID); err != nil {
						return err
					}
				}
			} else if pingAt == 0 || now-pingAt >= taskQuietMS {
				if pings >= 2 && now-last >= 3*taskQuietMS {
					target, err := recoveryTarget(ctx, tx, task, *owner, agents, now)
					if err != nil {
						return err
					}
					if err := requeueStalledTask(ctx, tx, task, *owner, target, now, "No agent action followed two recovery nudges. The previous execution is fenced. This task is waiting for another eligible worker."); err != nil {
						return err
					}
					ownershipChanged = true
					continue
				}
				if task.Status != "todo" {
					if _, err := tx.ExecContext(ctx, "UPDATE tasks SET status='stalled' WHERE id=?", task.ID); err != nil {
						return err
					}
				}
				current, err := readTask(ctx, tx, task.ProjectIdent, task.ID)
				if err != nil {
					return err
				}
				heading := "Stalled task: progress requested"
				instructions := fmt.Sprintf("No agent action has been observed for five minutes. Recovery nudge %d of 2. Continue task %s, or hand it to another agent with task_agents and task_reassign if you cannot complete it. Ask the user with task_ask only as a last resort. If you are waiting on CI, call task_ci_wait with the minutes you expect and then block on the run; amux pauses stalled-work nudges and automatic reassignment while you stay connected and the wait is active. With no new activity the task will be reassigned five minutes after the second nudge.", pings+1, task.ID)
				if task.Status == "todo" {
					heading = "Queued task reservation"
					instructions = fmt.Sprintf("Task %s is reserved to you but has not started. Reservation reminder %d of 2. Claim the task or release the reservation so an available agent can take it.", task.ID, pings+1)
				}
				payload, err := json.Marshal(map[string]any{
					"target": owner.SessionID, "project": task.ProjectIdent, "mode": "assigned", "require_idle": false,
					"reminder": true, "heading": heading,
					"instructions": instructions,
					"event":        map[string]any{"kind": "task_created", "project_ident": task.ProjectIdent, "created_at": now, "task": current, "comment": nil, "origin": nil},
				})
				if err != nil {
					return err
				}
				if nativeOwner {
					if _, err := emitRouterNotificationIn(ctx, tx, registry, "reclaim", event.UID, payload); err != nil {
						return err
					}
				} else {
					if _, err := insertTaskComment(ctx, tx, task.ID, "amux", "system", fmt.Sprintf("Stalled task recovery nudge %d of 2. The prior owner has no routable execution identity.", pings+1), nil, nil); err != nil {
						return err
					}
					// The system's own recovery message is not agent progress.
					if _, err := tx.ExecContext(ctx, "UPDATE tasks SET updated_at=? WHERE id=?", task.UpdatedAt, task.ID); err != nil {
						return err
					}
				}
				pings++
				pingAt = now
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO task_progress(task_id,owner_json,activity_at,ping_count,ping_at,paused_at) VALUES(?,?,?,?,?,?)
			 ON CONFLICT(task_id) DO UPDATE SET owner_json=excluded.owner_json,activity_at=excluded.activity_at,ping_count=excluded.ping_count,ping_at=excluded.ping_at,paused_at=excluded.paused_at`, task.ID, string(ownerJSON), last, pings, pingAt, pausedAt); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM task_ci_waits WHERE until_at<=?", now); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "DELETE FROM task_progress WHERE task_id IN (SELECT id FROM tasks WHERE status NOT IN ('todo','in_progress','stalled') OR (status='todo' AND owner_origin_json IS NULL AND owner_agent_id IS NULL))")
		return err
	})
	if err == nil {
		if ownershipChanged {
			s.wakeConversations()
		}
		_ = s.bus.Publish(eventbus.Event{Topic: eventbus.RouterChanged})
	}
	return err
}

func requeueStalledTask(ctx context.Context, tx *sql.Tx, task *Task, owner agent.Origin, target *RegisteredTargetIdentity, now int64, reason string) error {
	if err := commitTaskOwnerTransfer(ctx, tx, task, target, now); err != nil {
		return err
	}
	if target != nil {
		reason = fmt.Sprintf("No agent action followed two recovery nudges. The task was reassigned to session %s. Continue from published work.", target.Origin.SessionID)
	}
	if _, err := insertTaskComment(ctx, tx, task.ID, "amux", "system", reason, nil, nil); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE tasks SET updated_at=MAX(updated_at,?) WHERE id=?", now, task.ID); err != nil {
		return err
	}
	// Insert after the routing edit/comment, whose triggers reset release guards.
	if owner.SessionID != "" && owner.InstanceID != "" {
		if _, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO assignment_releases(task_id,session_id,instance_id) VALUES(?,?,?)", task.ID, owner.SessionID, owner.InstanceID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "INSERT OR REPLACE INTO task_recovery_sessions(task_id,session_id,instance_id) VALUES(?,?,?)", task.ID, owner.SessionID, owner.InstanceID); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM task_progress WHERE task_id=?", task.ID); err != nil {
		return err
	}
	current, err := readTask(ctx, tx, task.ProjectIdent, task.ID)
	if err != nil {
		return err
	}
	operation := uuid.NewSHA1(uuid.NameSpaceOID, []byte(fmt.Sprintf("reclaim:%s:%s:%d", task.ID, owner.InstanceID, task.UpdatedAt))).String()
	return recordTaskHandoff(ctx, tx, current, operation, owner, target, nil, now)
}

func conversationRevoked(ctx context.Context, q queryer, id string) (bool, error) {
	var revoked bool
	err := q.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM thread_revoked WHERE conversation_id=?)", id).Scan(&revoked)
	return revoked, err
}

// Real owner messages resume work immediately, including submission result
// comments; a stalled status must not break the submission's active-state CAS.
func resumeStalledTask(ctx context.Context, q queryer, id string, owner *agent.Origin) (bool, error) {
	if owner == nil || id == "" {
		return false, nil
	}
	result, err := q.ExecContext(ctx, `UPDATE tasks SET status='in_progress' WHERE id=? AND status='stalled'
 AND json_extract(owner_origin_json,'$.session_id')=? AND json_extract(owner_origin_json,'$.instance_id')=?
 AND json_extract(owner_origin_json,'$.provider')=? AND json_extract(owner_origin_json,'$.os')=?`, id, owner.SessionID, owner.InstanceID, owner.Provider, owner.OS)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	return count > 0, err
}

// releaseWaitingDelegation returns a reserved delegated task to the open queue
// while its target is unfinished. Automatic assignment offers it again once the
// target is done.
func releaseWaitingDelegation(ctx context.Context, tx *sql.Tx, task *Task) error {
	if _, err := tx.ExecContext(ctx, `UPDATE tasks SET owner_agent_id=NULL,owner_origin_json=NULL,routing_json=`+autoRoutingSQL+`,started_at=NULL WHERE id=?`, task.ID); err != nil {
		return err
	}
	if _, err := insertTaskComment(ctx, tx, task.ID, "amux", "system", "This task waits for its delegated task to finish. Its reservation was released; amux assigns it again when that task is done.", nil, nil); err != nil {
		return err
	}
	// The system's own note is not agent progress.
	if _, err := tx.ExecContext(ctx, "UPDATE tasks SET updated_at=? WHERE id=?", task.UpdatedAt, task.ID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "DELETE FROM task_progress WHERE task_id=?", task.ID)
	return err
}

// MaxCIWaitMinutes bounds one declared CI wait; the owner extends it by asking again.
const MaxCIWaitMinutes = 60

// SetTaskCIWait records that the exact owner blocks on CI for the given minutes.
// Stalled-work recovery pauses until then. Zero minutes ends the wait.
func (s *Store) SetTaskCIWait(ctx context.Context, project, id string, actor agent.Origin, minutes int) error {
	if minutes < 0 || minutes > MaxCIWaitMinutes {
		return fmt.Errorf("%w: minutes must be between 0 and %d", ErrTaskConflict, MaxCIWaitMinutes)
	}
	project = projectid.NormalizeIdent(project)
	return s.taskMutation(ctx, &actor, func(tx *sql.Tx, normalized *agent.Origin) error {
		task, err := readTask(ctx, tx, project, id)
		if err != nil {
			return err
		}
		if task == nil {
			return ErrTaskNotFound
		}
		if task.OwnerOrigin == nil || *task.OwnerOrigin != *normalized || !IsActiveTaskStatus(task.Status) {
			return ErrTaskOwnership
		}
		if minutes == 0 {
			_, err = tx.ExecContext(ctx, "DELETE FROM task_ci_waits WHERE task_id=?", id)
			return err
		}
		raw, err := json.Marshal(normalized)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO task_ci_waits(task_id,owner_json,until_at) VALUES(?,?,?)
 ON CONFLICT(task_id) DO UPDATE SET owner_json=excluded.owner_json,until_at=excluded.until_at`,
			id, string(raw), time.Now().UTC().Add(time.Duration(minutes)*time.Minute).UnixMilli())
		return err
	})
}

// ciWaitActive reports whether this exact owner declared a CI wait that has not
// ended. A wait holds only while the owner's client is connected, so an agent
// that died mid-wait is still recovered.
func ciWaitActive(ctx context.Context, tx *sql.Tx, task *Task, ownerJSON, session string, agents []AgentPresence, now int64) (bool, error) {
	var until int64
	if err := tx.QueryRowContext(ctx, "SELECT COALESCE(MAX(until_at),0) FROM task_ci_waits WHERE task_id=? AND owner_json=?", task.ID, ownerJSON).Scan(&until); err != nil || until <= now {
		return false, err
	}
	for _, peer := range agents {
		if peer.ProjectIdent == task.ProjectIdent && peer.Origin.SessionID == session {
			return true, nil
		}
	}
	return false, nil
}
