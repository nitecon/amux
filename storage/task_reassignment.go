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

var ErrProjectNotCheckedOut = errors.New("project not checked out on any machine")

func resumeCommentedTask(ctx context.Context, tx *sql.Tx, task *Task) (*Task, error) {
	if task.Status != "user_review" && task.Status != "done" {
		return task, nil
	}
	if err := ordinaryWorkflowTask(ctx, tx, task); err != nil {
		if errors.Is(err, ErrTaskUnsupported) {
			return task, nil
		}
		return nil, err
	}
	var err error
	if task.Status == "done" {
		err = reopenDoneTask(ctx, tx, task)
	} else {
		err = resumeTaskOnUserComment(ctx, tx, task)
	}
	if err != nil {
		return nil, err
	}
	return readTask(ctx, tx, task.ProjectIdent, task.ID)
}

// routeTaskComment keeps live work with its owner. A task whose execution has
// disappeared goes back through normal assignment on a machine with a checkout.
func routeTaskComment(ctx context.Context, tx *sql.Tx, task *Task, explicit bool) error {
	if task.Status != "todo" && !IsActiveTaskStatus(task.Status) && task.Status != "user_review" {
		if explicit {
			return fmt.Errorf("%w: task is %s", ErrTaskConflict, task.Status)
		}
		return nil
	}
	var checkedOut bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM "+goMachineCheckoutsTable+" WHERE project_ident=? AND unavailable=0)", task.ProjectIdent).Scan(&checkedOut); err != nil {
		return err
	}
	if !checkedOut {
		if explicit {
			return ErrProjectNotCheckedOut
		}
		return nil
	}
	if task.Status == "todo" && task.OwnerOrigin == nil && task.OwnerAgentID == nil {
		return nil
	}
	now := time.Now()
	directory, err := readTargetDirectory(ctx, tx, task.ProjectIdent, now)
	if err != nil {
		return err
	}
	if task.OwnerOrigin != nil && (task.Status != "stalled" || task.WaitingOnUser) {
		for _, entry := range directory.Targets {
			if entry.Target.Origin == *task.OwnerOrigin {
				return nil
			}
		}
		parked, err := parkedTaskAgent(ctx, tx, task.ProjectIdent, *task.OwnerOrigin, now)
		if err != nil || parked != nil {
			return err
		}
	}
	if task.Status == "user_review" {
		return nil // The review workflow has already selected its resume target.
	}
	if err := ensureTaskNotManagedDispatch(ctx, tx, task.ID); err != nil {
		if !explicit && errors.Is(err, ErrTaskConflict) {
			return nil
		}
		return err
	}
	var route TaskRouting
	if err := json.Unmarshal(task.Routing, &route); err != nil {
		return err
	}
	if route.Mode != "machine" {
		route.Mode, route.Target = "auto", nil
	}
	route.RequireCheckout = true
	return commitTaskTransfer(ctx, tx, task, nil, route, now.UnixMilli())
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
		// A task its schedule keeps on one machine is not reserved for a worker
		// registered under another hostname. It rejoins the queue for that machine.
		if preferred != nil && taskRoutingHostname(task.Routing) != "" {
			var hostname sql.NullString
			err := tx.QueryRowContext(ctx, `SELECT hostname FROM task_target_presence WHERE project_ident=? AND session_id=?
 ORDER BY seen_at DESC,instance_id LIMIT 1`, task.ProjectIdent, preferred.Origin.SessionID).Scan(&hostname)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return nil, err
			}
			if !onRoutedMachine(task.Routing, &hostname.String) {
				preferred = nil
				if _, err := tx.ExecContext(ctx, "UPDATE tasks SET routing_json="+autoRoutingSQL+" WHERE id=? AND project_ident=?", task.ID, task.ProjectIdent); err != nil {
					return nil, err
				}
			}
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
	route, err := json.Marshal(sessionTaskRouting{Mode: "session", Target: preferred, Hostname: taskRoutingHostname(queued.Routing)})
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
func (s *Store) ReassignTask(ctx context.Context, project, id string, actor agent.Origin, target TaskMachineTarget, now time.Time) (*Task, error) {
	if auth.EnrolledMachineID(ctx) != "" {
		return nil, fmt.Errorf("%w: enrolled reassignment needs confirmed publication", ErrTaskConflict)
	}
	return s.assignTask(ctx, project, id, &actor, target, nil, now, false)
}

func (s *Store) HandoffTask(ctx context.Context, project, id string, actor agent.Origin, target TaskMachineTarget, proof TaskHandoffProof, now time.Time) (*Task, error) {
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
func (s *Store) AssignTaskFromUser(ctx context.Context, project, id string, target TaskMachineTarget, now time.Time) (*Task, error) {
	return s.assignTask(ctx, project, id, nil, target, nil, now, true)
}

func (s *Store) assignTask(ctx context.Context, project, id string, actor *agent.Origin, target TaskMachineTarget, proof *TaskHandoffProof, now time.Time, human bool) (*Task, error) {
	project = projectid.NormalizeIdent(project)
	if !target.Valid() {
		return nil, fmt.Errorf("%w: machine and provider are required", ErrTaskMetadataInput)
	}
	var result *Task
	err := s.taskMutation(ctx, actor, func(tx *sql.Tx, currentActor *agent.Origin) error {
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
		if proof != nil {
			if err := verifyTaskHandoffProof(ctx, tx, task, proof); err != nil {
				return err
			}
		}
		requiredOS, err := platform.RequiredOS(task.Labels)
		if err != nil {
			return fmt.Errorf("%w: invalid task OS labels: %v", ErrTaskConflict, err)
		}
		if _, err := registeredMachineOrigin(ctx, tx, task.ProjectIdent, target, requiredOS, now); err != nil {
			return err
		}
		// A scheduled occurrence stays on the machine its schedule named.
		route := TaskRouting{Mode: "machine", Target: &target, Hostname: taskRoutingHostname(task.Routing)}
		if route.Hostname != "" {
			directory, err := readTargetDirectory(ctx, tx, task.ProjectIdent, now)
			if err != nil {
				return err
			}
			for _, entry := range directory.Targets {
				if target.Matches(entry.Agent) && !onRoutedMachine(task.Routing, entry.Hostname) {
					return fmt.Errorf("%w: this task runs only on machine %s; change the hostname of its schedule to move it", ErrTaskConflict, route.Hostname)
				}
			}
		}
		if err := commitTaskTransfer(ctx, tx, task, nil, route, now.UnixMilli()); err != nil {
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
		comment := fmt.Sprintf("Task reassigned to machine %s with provider %s. Previous assignment: %s.", target.MachineID, target.Provider, previous)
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

// reopenDoneTask returns a completed task to the queue, reserved for the
// agent that finished it. When that agent cannot be reached the task joins
// the automatic queue.
func reopenDoneTask(ctx context.Context, tx *sql.Tx, task *Task) error {
	preferred, err := resumeTarget(ctx, tx, task)
	if err != nil {
		return err
	}
	// The transition from done is a user control. A comment that reports a
	// defect is the one agent action allowed to use it.
	queued, err := applyTaskWorkflow(ctx, tx, task, TaskWorkflowUpdate{Status: "todo", Policy: TaskTransitionPolicy{HumanRequest: true}}, nil, false)
	if err != nil {
		return err
	}
	if preferred == nil {
		_, err = tx.ExecContext(ctx, `UPDATE tasks SET owner_agent_id=NULL,owner_origin_json=NULL,started_at=NULL,routing_json=`+autoRoutingSQL+` WHERE id=? AND project_ident=?`,
			queued.ID, queued.ProjectIdent)
		return err
	}
	return reserveResumedTask(ctx, tx, queued, preferred)
}
