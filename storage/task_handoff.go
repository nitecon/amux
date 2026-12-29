package storage

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nitecon/amux/auth"
	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/tasks/platform"
	"github.com/nitecon/amux/worker/identity/agent"
)

func migrateTaskHandoff(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS task_handoffs (
 task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
 operation_id TEXT NOT NULL, previous_json TEXT NOT NULL, target_json TEXT,
 result_json TEXT NOT NULL, published_commit TEXT NOT NULL DEFAULT '',
 instructions TEXT NOT NULL DEFAULT '', proof_json TEXT NOT NULL DEFAULT '', forced INTEGER NOT NULL DEFAULT 0,
 created_at INTEGER NOT NULL, PRIMARY KEY(task_id,operation_id));
 CREATE TABLE IF NOT EXISTS task_checkout_blocks (
 task_id TEXT PRIMARY KEY REFERENCES tasks(id) ON DELETE CASCADE,
 owner_json TEXT NOT NULL, reason TEXT NOT NULL);
 CREATE TABLE IF NOT EXISTS task_revisions (
 task_id TEXT PRIMARY KEY REFERENCES tasks(id) ON DELETE CASCADE, revision INTEGER NOT NULL);
 CREATE TRIGGER IF NOT EXISTS amux_task_revision AFTER UPDATE ON tasks BEGIN
 INSERT INTO task_revisions(task_id,revision) VALUES(NEW.id,1)
 ON CONFLICT(task_id) DO UPDATE SET revision=revision+1;
 END;
 CREATE INDEX IF NOT EXISTS amux_handoff_task_actions ON task_events(
 project_ident,json_extract(task_json,'$.id'),json_extract(origin_json,'$.session_id'),
 json_extract(origin_json,'$.instance_id'),created_at)
 WHERE json_valid(task_json) AND json_valid(origin_json);
 CREATE INDEX IF NOT EXISTS amux_handoff_provider_actions ON amux_thread_events(conversation_id,instance_id,created_at);
 CREATE INDEX IF NOT EXISTS task_handoffs_latest ON task_handoffs(task_id,created_at);`)
	if err != nil {
		return err
	}
	hasPause, err := sqliteTableHasColumn(ctx, tx, "task_progress", "paused_at")
	if err != nil || hasPause {
		return err
	}
	_, err = tx.ExecContext(ctx, "ALTER TABLE task_progress ADD COLUMN paused_at INTEGER NOT NULL DEFAULT 0")
	return err
}

// TaskHandoffProof binds the sender's clean checkout verification to the exact
// task version, remote branch, and requested operation.
type TaskHandoffProof struct {
	OperationID  string `json:"operation_id"`
	Revision     int64  `json:"revision"`
	Repository   string `json:"repository"`
	Remote       string `json:"remote"`
	Branch       string `json:"branch"`
	Commit       string `json:"commit"`
	Instructions string `json:"instructions,omitempty"`
	Confirmed    bool   `json:"confirmed"`
}

type TaskHandoffReceipt struct {
	OperationID     string       `json:"operation_id"`
	Previous        agent.Origin `json:"previous"`
	PublishedCommit string       `json:"published_commit,omitempty"`
	Instructions    string       `json:"instructions,omitempty"`
	Forced          bool         `json:"forced"`
}

func requireCurrentTaskExecution(ctx context.Context, q queryer, task *Task, actor *agent.Origin) error {
	if actor == nil || task.Handoff == nil {
		return nil
	}
	origin, err := json.Marshal(actor)
	if err != nil {
		return err
	}
	var retired bool
	if err := q.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM task_handoffs WHERE task_id=? AND previous_json=?)",
		task.ID, string(origin)).Scan(&retired); err != nil {
		return err
	}
	if retired {
		return ErrTaskOwnership
	}
	return nil
}

func verifyTaskHandoffProof(ctx context.Context, q queryer, task *Task, proof *TaskHandoffProof) error {
	if proof == nil || !proof.Confirmed || !canonicalUUID(proof.OperationID) || proof.OperationID == "00000000-0000-0000-0000-000000000000" || len(proof.Instructions) > 8_000 {
		return fmt.Errorf("%w: a confirmed handoff proof and operation UUID are required", ErrTaskConflict)
	}
	if task.Revision != proof.Revision {
		return fmt.Errorf("%w: task changed since the checkout was verified", ErrTaskConflict)
	}
	binding, err := readTaskCheckoutBinding(ctx, q, task.ProjectIdent, task.ID)
	if err != nil {
		return err
	}
	_, decodeErr := hex.DecodeString(proof.Commit)
	if binding == nil || !binding.Published || binding.Repository != proof.Repository || binding.Remote != proof.Remote || binding.Branch != proof.Branch ||
		decodeErr != nil || (len(proof.Commit) != 40 && len(proof.Commit) != 64) || proof.Commit != strings.ToLower(proof.Commit) {
		return fmt.Errorf("%w: the verified commit must belong to the task's published checkout binding", ErrTaskConflict)
	}
	return nil
}

// SetTaskCheckoutBlock persists a checkout prerequisite for the current
// execution. Clearing or changing it cannot affect a successor.
func (s *Store) SetTaskCheckoutBlock(ctx context.Context, project, id string, actor agent.Origin, reason string) error {
	project = projectid.NormalizeIdent(project)
	reason = strings.TrimSpace(reason)
	if len(reason) > 4000 {
		return fmt.Errorf("%w: checkout block reason exceeds 4000 bytes", ErrTaskConflict)
	}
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
		if _, err := readAgentAttribution(ctx, tx, task.ProjectIdent, *normalized); err != nil {
			return err
		}
		if reason == "" {
			resolved, err := resolveCheckoutQuestions(ctx, tx, id)
			if err != nil {
				return err
			}
			count, err := resolved.RowsAffected()
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "DELETE FROM task_checkout_blocks WHERE task_id=?", id); err != nil || count == 0 {
				return err
			}
			_, err = insertTaskComment(ctx, tx, id, "amux", "system", "Checkout no longer blocks this task.", nil, nil)
			return err
		}
		raw, err := json.Marshal(normalized)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO task_checkout_blocks(task_id,owner_json,reason) VALUES(?,?,?)
 ON CONFLICT(task_id) DO UPDATE SET owner_json=excluded.owner_json,reason=excluded.reason`, id, string(raw), reason)
		return err
	})
}

// commitTaskOwnerTransfer is the SQLite settlement shared by explicit handoff
// and timed recovery. Requeue without a candidate retains the same transcript
// and queued prompts but fences its former execution immediately.
func commitTaskOwnerTransfer(ctx context.Context, tx *sql.Tx, task *Task, target *RegisteredTargetIdentity, now int64) error {
	// A transferred task keeps the machine its schedule names.
	routing := sessionTaskRouting{Mode: "auto", Hostname: taskRoutingHostname(task.Routing)}
	if target != nil {
		routing.Mode, routing.Target = "session", target
	}
	return commitTaskTransfer(ctx, tx, task, target, routing, now)
}

func commitTaskTransfer(ctx context.Context, tx *sql.Tx, task *Task, execution *RegisteredTargetIdentity, routing any, now int64) error {
	var ownerID, owner any
	if execution != nil {
		encoded, err := json.Marshal(execution.Origin)
		if err != nil {
			return err
		}
		ownerID, owner = execution.Origin.SessionID, string(encoded)
	}
	routingJSON, err := json.Marshal(routing)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE tasks SET status='todo',owner_agent_id=?,owner_origin_json=?,
 routing_json=?,started_at=NULL,done_at=NULL,updated_at=? WHERE id=? AND project_ident=?`,
		ownerID, owner, string(routingJSON), now, task.ID, task.ProjectIdent); err != nil {
		return err
	}
	if execution == nil {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO thread_revoked(conversation_id,revoked_at)
 SELECT id,? FROM amux_threads WHERE task_id=?`, now, task.ID); err != nil {
			return err
		}
		if err := handoffConversationCommands(ctx, tx, task.ID, "", now); err != nil {
			return err
		}
	} else {
		identity, err := readRegisteredAgentForSession(ctx, tx, task.ProjectIdent, execution.Origin)
		if err != nil {
			return err
		}
		principal := auth.PrincipalID(ctx)
		if identity != nil {
			principal = identity.MachineID
		} else if principal == "" {
			err := tx.QueryRowContext(ctx, "SELECT principal FROM amux_threads WHERE id=?", task.ID).Scan(&principal)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		if _, err := openOwnedThread(ctx, tx, task.ProjectIdent, task.ID, task.ID, execution.Origin, principal); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM amux_thread_runs WHERE task_id=?", task.ID); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "DELETE FROM task_checkout_blocks WHERE task_id=?", task.ID)
	return err
}

func recoveryTarget(ctx context.Context, tx *sql.Tx, task *Task, owner agent.Origin, live []AgentPresence, now int64) (*RegisteredTargetIdentity, error) {
	directory, err := readTargetDirectory(ctx, tx, task.ProjectIdent, time.UnixMilli(now))
	if err != nil {
		return nil, err
	}
	prior, err := readRegisteredAgentForSession(ctx, tx, task.ProjectIdent, owner)
	if err != nil {
		return nil, err
	}
	for _, entry := range directory.Targets {
		origin := entry.Target.Origin
		if origin.SessionID == owner.SessionID || (prior != nil && (entry.Agent == nil || entry.Agent.ID == prior.ID)) || !platform.Matches(task.Labels, origin.OS) ||
			(entry.Agent != nil && entry.Agent.Chat) {
			continue
		}
		for _, candidate := range live {
			if !candidate.AvailableForHandoff(task, origin) || !onRoutedMachine(task.Routing, candidate.Hostname) {
				continue
			}
			available, err := handoffTargetHasCapacity(ctx, tx, task, origin)
			if err != nil {
				return nil, err
			}
			if !available {
				continue
			}
			if err := ensureReviewer(ctx, tx, task, &origin); err != nil {
				if errors.Is(err, ErrTaskConflict) || errors.Is(err, ErrTaskOwnership) {
					continue
				}
				return nil, err
			}
			return &entry.Target, nil
		}
	}
	return nil, nil
}

func handoffTargetHasCapacity(ctx context.Context, q queryer, task *Task, target agent.Origin) (bool, error) {
	var busy bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM tasks
 WHERE id<>? AND project_ident=? AND NOT EXISTS(SELECT 1 FROM task_questions q WHERE q.task_id=tasks.id AND q.answered_at IS NULL) AND status IN ('todo','in_progress','stalled')
 AND json_extract(owner_origin_json,'$.session_id')=?)`, task.ID, task.ProjectIdent, target.SessionID).Scan(&busy)
	return !busy, err
}

// AvailableForHandoff checks the presence facts shared by preview and settlement.
func (candidate AgentPresence) AvailableForHandoff(task *Task, origin agent.Origin) bool {
	return candidate.ProjectIdent == task.ProjectIdent && candidate.Origin == origin && candidate.State == "idle" &&
		!candidate.Busy && !candidate.Draft && candidate.AutoAssign && (task.Goal == nil || sameOptionalString(candidate.Goal, task.Goal))
}

func recordTaskHandoff(ctx context.Context, tx *sql.Tx, result *Task, operation string, previous agent.Origin, target any, proof *TaskHandoffProof, now int64) error {
	old, err := json.Marshal(previous)
	if err != nil {
		return err
	}
	next, err := json.Marshal(target)
	if err != nil {
		return err
	}
	receipt := &TaskHandoffReceipt{OperationID: operation, Previous: previous, Forced: proof == nil}
	var proofJSON string
	if proof != nil {
		receipt.PublishedCommit, receipt.Instructions = proof.Commit, proof.Instructions
		encoded, err := json.Marshal(proof)
		if err != nil {
			return err
		}
		proofJSON = string(encoded)
	}
	result.Handoff = receipt
	snapshot, err := json.Marshal(result)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO task_handoffs(task_id,operation_id,previous_json,target_json,result_json,published_commit,instructions,proof_json,forced,created_at)
 VALUES(?,?,?,?,?,?,?,?,?,?)`, result.ID, operation, string(old), string(next), string(snapshot), receipt.PublishedCommit, receipt.Instructions, proofJSON, receipt.Forced, now)
	return err
}

func taskHandoffResult(ctx context.Context, q queryer, project, taskID string, proof TaskHandoffProof, actor agent.Origin, target TaskMachineTarget) (*Task, error) {
	var previous, next, snapshot, storedProof string
	err := q.QueryRowContext(ctx, `SELECT h.previous_json,h.target_json,h.result_json,h.proof_json FROM task_handoffs h
 JOIN tasks t ON t.id=h.task_id WHERE t.project_ident=? AND h.task_id=? AND h.operation_id=?`, project, taskID, proof.OperationID).Scan(&previous, &next, &snapshot, &storedProof)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var recordedActor agent.Origin
	var recordedTarget TaskMachineTarget
	var recordedProof TaskHandoffProof
	if json.Unmarshal([]byte(previous), &recordedActor) != nil || json.Unmarshal([]byte(next), &recordedTarget) != nil ||
		json.Unmarshal([]byte(storedProof), &recordedProof) != nil || actor != recordedActor || target != recordedTarget || proof != recordedProof {
		return nil, fmt.Errorf("%w: handoff operation already belongs to another request", ErrTaskConflict)
	}
	var task Task
	if err := json.Unmarshal([]byte(snapshot), &task); err != nil {
		return nil, err
	}
	return &task, nil
}
