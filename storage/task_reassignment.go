package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nitecon/amux/auth"
	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/tasks/platform"
	"github.com/nitecon/amux/worker/identity/agent"
)

func ensureTaskNotManagedDispatch(ctx context.Context, q queryer, taskID string) error {
	var table bool
	if err := q.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='task_dispatches')").Scan(&table); err != nil {
		return err
	}
	if table {
		var managed bool
		if err := q.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM task_dispatches WHERE task_id=?)", taskID).Scan(&managed); err != nil {
			return err
		}
		if managed {
			return fmt.Errorf("%w: dispatch tasks use the dispatch handoff API", ErrTaskConflict)
		}
	}
	return nil
}

// resumeTaskOnUserComment queues the reply for the worker that last ran the
// task: a parked task agent whose worker pool is live, or a standalone worker
// with a compatible live registration.
func resumeTaskOnUserComment(ctx context.Context, tx *sql.Tx, task *Task) error {
	preferred, err := resumeTarget(ctx, tx, task)
	if err != nil {
		return err
	}
	queued, err := applyTaskWorkflow(ctx, tx, task, TaskWorkflowUpdate{Status: "todo", Policy: TaskTransitionPolicy{HumanRequest: true}}, nil, false)
	if err != nil {
		return err
	}
	return reserveResumedTask(ctx, tx, queued, preferred)
}

// resumeTarget reads the worker a task in user review returns to. Call it
// before the task leaves user review.
func resumeTarget(ctx context.Context, tx *sql.Tx, task *Task) (*RegisteredTargetIdentity, error) {
	now := time.Now()
	previous := task.CompletionOwner
	if previous == nil {
		previous = task.OwnerOrigin
	}
	var preferred *RegisteredTargetIdentity
	if previous != nil {
		directory, err := readTargetDirectory(ctx, tx, task.ProjectIdent, now)
		if err != nil {
			return nil, err
		}
		osName, err := platform.RequiredOS(task.Labels)
		if err != nil {
			return nil, err
		}
		parked, err := parkedTaskAgent(ctx, tx, task.ProjectIdent, *previous, now)
		if err != nil {
			return nil, err
		}
		if parked != nil && (osName == "" || osName == parked.Origin.OS) {
			preferred = parked
		}
		for _, entry := range directory.Targets {
			if parked != nil {
				break
			}
			origin := entry.Target.Origin
			if origin.SessionID != previous.SessionID || origin.Provider != previous.Provider || (osName != "" && osName != origin.OS) {
				continue
			}
			if preferred != nil {
				preferred = nil
				break
			}
			preferred = &entry.Target
		}
	}
	return preferred, nil
}

// reserveResumedTask routes a task that just returned to the queue to the
// worker resumeTarget chose.
func reserveResumedTask(ctx context.Context, tx *sql.Tx, queued *Task, preferred *RegisteredTargetIdentity) error {
	if preferred == nil {
		return nil
	}
	if err := ensureReviewer(ctx, tx, queued, &preferred.Origin); err != nil {
		if errors.Is(err, ErrTaskConflict) || errors.Is(err, ErrTaskOwnership) {
			return nil
		}
		return err
	}
	owner, err := json.Marshal(preferred.Origin)
	if err != nil {
		return err
	}
	route, err := json.Marshal(TaskRouting{Mode: "session", Target: preferred})
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE tasks SET owner_agent_id=?,owner_origin_json=?,routing_json=? WHERE id=? AND project_ident=?`,
		preferred.Origin.SessionID, string(owner), string(route), queued.ID, queued.ProjectIdent)
	return err
}

// parkedTaskAgent returns the last registration of a task agent whose worker
// pool still reports task slots. The agent holds no slot between runs, so its
// own lease has lapsed; an idle slot of that pool hosts its session again when
// the task returns to it.
func parkedTaskAgent(ctx context.Context, q queryer, project string, previous agent.Origin, now time.Time) (*RegisteredTargetIdentity, error) {
	identity, err := readRegisteredAgentForSession(ctx, q, project, previous)
	if err != nil || (identity != nil && identity.Chat) {
		return nil, err
	}
	var live bool
	err = q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM amux_presence_agents slot
 JOIN (SELECT source FROM amux_presence_agents WHERE project_ident=?1 AND session_id=?2 AND instr(source,'/')>0
  ORDER BY seen_at DESC LIMIT 1) parked
 ON substr(slot.source,1,instr(slot.source,'/'))=substr(parked.source,1,instr(parked.source,'/'))
 WHERE slot.project_ident=?1 AND slot.state!='gone' AND slot.seen_at>=?3 AND slot.source NOT LIKE '%/chat')`,
		project, previous.SessionID, now.UnixMilli()-targetRegistrationLease).Scan(&live)
	if err != nil || !live {
		return nil, err
	}
	var raw string
	var target RegisteredTargetIdentity
	err = q.QueryRowContext(ctx, `SELECT origin_json,generation FROM task_target_presence
 WHERE project_ident=? AND session_id=? AND advertised=1 ORDER BY seen_at DESC,instance_id LIMIT 1`, project, previous.SessionID).Scan(&raw, &target.Generation)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &target, json.Unmarshal([]byte(raw), &target.Origin)
}

// ReassignTask atomically transfers an ordinary active task from its exact
// current owner to a fresh, compatible registered execution.
func (s *Store) ReassignTask(ctx context.Context, project, id string, actor agent.Origin, target RegisteredTargetIdentity, now time.Time) (*Task, error) {
	if auth.EnrolledMachineID(ctx) != "" {
		return nil, fmt.Errorf("%w: enrolled reassignment needs confirmed publication", ErrTaskConflict)
	}
	return s.assignTask(ctx, project, id, &actor, target, nil, now, false)
}

func (s *Store) HandoffTask(ctx context.Context, project, id string, actor agent.Origin, target RegisteredTargetIdentity, proof TaskHandoffProof, now time.Time) (*Task, error) {
	project = projectid.NormalizeIdent(project)
	if machine := auth.EnrolledMachineID(ctx); machine != "" {
		identity, err := readRegisteredAgentForSession(ctx, s.db, project, actor)
		if err != nil {
			return nil, err
		}
		if identity == nil || identity.MachineID != machine {
			return nil, ErrTaskOwnership
		}
	}
	if receipt, err := taskHandoffResult(ctx, s.db, project, id, proof, actor, target); err != nil || receipt != nil {
		return receipt, err
	}
	return s.assignTask(ctx, project, id, &actor, target, &proof, now, false)
}

// AssignTaskFromUser assigns an ordinary active task from a human session.
func (s *Store) AssignTaskFromUser(ctx context.Context, project, id string, target RegisteredTargetIdentity, now time.Time) (*Task, error) {
	return s.assignTask(ctx, project, id, nil, target, nil, now, true)
}

func (s *Store) assignTask(ctx context.Context, project, id string, actor *agent.Origin, target RegisteredTargetIdentity, proof *TaskHandoffProof, now time.Time, human bool) (*Task, error) {
	project = projectid.NormalizeIdent(project)
	origin, err := agent.NormalizeOrigin(&target.Origin)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid reassignment target origin", ErrTaskMetadataInput)
	}
	target.Origin = *origin
	if !canonicalUUID(target.Generation) || target.Generation == "00000000-0000-0000-0000-000000000000" {
		return nil, fmt.Errorf("%w: reassignment target generation must be a canonical UUID", ErrTaskMetadataInput)
	}

	var result *Task
	err = s.taskMutation(ctx, actor, func(tx *sql.Tx, currentActor *agent.Origin) error {
		if proof != nil {
			prior, err := taskHandoffResult(ctx, tx, project, id, *proof, *currentActor, target)
			if err != nil || prior != nil {
				result = prior
				return err
			}
		}
		task, err := readTask(ctx, tx, project, id)
		if err != nil {
			return err
		}
		if task == nil {
			return ErrTaskNotFound
		}
		if err := ensureTaskNotManagedDispatch(ctx, tx, task.ID); err != nil {
			return err
		}
		if task.Status != "todo" && !IsActiveTaskStatus(task.Status) {
			return fmt.Errorf("%w: only active tasks can be reassigned", ErrTaskConflict)
		}
		if !human && (currentActor == nil || task.OwnerOrigin == nil || *task.OwnerOrigin != *currentActor) {
			return ErrTaskOwnership
		}
		if err := requireCurrentTaskExecution(ctx, tx, task, &target.Origin); err != nil {
			return err
		}
		if proof != nil {
			if err := verifyTaskHandoffProof(ctx, tx, task, proof); err != nil {
				return err
			}
			if target.Origin.SessionID == currentActor.SessionID {
				return fmt.Errorf("%w: handoff requires another agent", ErrTaskConflict)
			}
			registered, err := readRegisteredAgentForSession(ctx, tx, project, target.Origin)
			if err != nil {
				return err
			}
			if auth.EnrolledMachineID(ctx) != "" && registered == nil {
				return fmt.Errorf("%w: recipient has no enrolled agent identity", ErrTaskConflict)
			}
			presence, _, err := livePresenceSnapshot(ctx, tx, now.UnixMilli())
			if err != nil {
				return err
			}
			var available bool
			for _, candidate := range presence {
				available = available || candidate.AvailableForHandoff(task, target.Origin)
			}
			free, err := handoffTargetHasCapacity(ctx, tx, task, target.Origin)
			if err != nil {
				return err
			}
			if !available || !free {
				return fmt.Errorf("%w: recipient is not idle and eligible to adopt the task", ErrTaskConflict)
			}
		}
		requiredOS, err := platform.RequiredOS(task.Labels)
		if err != nil {
			return fmt.Errorf("%w: invalid task OS labels: %v", ErrTaskConflict, err)
		}
		if requiredOS != "" && requiredOS != target.Origin.OS {
			return fmt.Errorf("%w: target agent OS does not match task labels", ErrTaskConflict)
		}
		if enabled, err := providerEnabled(ctx, tx, target.Origin.Provider); err != nil {
			return err
		} else if !enabled {
			return fmt.Errorf("%w: target agent provider is disabled", ErrTaskConflict)
		}
		if _, err := validateRegisteredTaskTarget(ctx, tx, task.ProjectIdent, &target, nil, now); err != nil {
			return err
		}
		if err := ensureReviewer(ctx, tx, task, &target.Origin); err != nil {
			return err
		}
		if err := rejectChatOwner(ctx, tx, &target.Origin); err != nil {
			return err
		}
		// A human selection can arrive after automatic assignment to the same
		// execution. Preserve its conversation, commands and active checkout.
		if human && task.OwnerOrigin != nil && *task.OwnerOrigin == target.Origin {
			routing, err := json.Marshal(TaskRouting{Mode: "session", Target: &target})
			if err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, "UPDATE tasks SET routing_json=?,updated_at=? WHERE id=? AND routing_json<>?", string(routing), now.UnixMilli(), task.ID, string(routing)); err != nil {
				return err
			}
			result, err = readTask(ctx, tx, project, id)
			return err
		}
		if err := commitTaskOwnerTransfer(ctx, tx, task, &target, now.UnixMilli()); err != nil {
			return err
		}
		previous := "unclaimed"
		if task.OwnerOrigin != nil {
			encoded, err := json.Marshal(task.OwnerOrigin)
			if err != nil {
				return err
			}
			previous = string(encoded)
		} else if task.OwnerAgentID != nil {
			previous = *task.OwnerAgentID
		}
		comment := fmt.Sprintf("Task reassigned to agent session %s. Instance at handoff: %s. The worker may start under a new execution instance. Previous assignment: %s.", target.Origin.SessionID, target.Origin.InstanceID, previous)
		commenter, role := "user", "user"
		if currentActor != nil {
			commenter, role = currentActor.SessionID, "agent"
		}
		if _, err := insertTaskComment(ctx, tx, id, commenter, role, comment, nil, currentActor); err != nil {
			return err
		}
		result, err = readTask(ctx, tx, task.ProjectIdent, id)
		if err == nil && proof != nil {
			err = recordTaskHandoff(ctx, tx, result, proof.OperationID, *currentActor, &target, proof, now.UnixMilli())
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	s.wakeConversations()
	return result, nil
}
