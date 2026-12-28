package storage

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
	"github.com/nitecon/amux/worker/identity/agent"
)

const workerHandoffMigration = 49

type WorkerHandoffState string

const (
	WorkerHandoffStaged    WorkerHandoffState = "staged"
	WorkerHandoffFrozen    WorkerHandoffState = "frozen"
	WorkerHandoffCompleted WorkerHandoffState = "completed"
	workerHandoffCancelled WorkerHandoffState = "cancelled"
)

var ErrWorkerHandoffFrozen = errors.New("worker run is fenced by a handoff")
var ErrWorkerPromptClaimPending = errors.New("a prompt claim is in progress; retry handoff confirmation")

// WorkerHandoff is local intent for one exact worker execution. The gateway
// remains authoritative for whether the task was transferred.
type WorkerHandoff struct {
	OperationID string
	Owner       agent.Origin
	Generation  int64
	Directory   string
	Request     json.RawMessage
	State       WorkerHandoffState
}

func migrateWorkerHandoffs(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS amux_thread_worker_handoffs(
 operation_id TEXT PRIMARY KEY, run_id TEXT NOT NULL REFERENCES amux_thread_worker_runs(id),
 owner_json TEXT NOT NULL, generation INTEGER NOT NULL CHECK(generation > 0), directory TEXT NOT NULL CHECK(directory <> ''),
 request_json TEXT NOT NULL, state TEXT NOT NULL CHECK(state IN ('staged','frozen','completed','cancelled')));
 CREATE UNIQUE INDEX IF NOT EXISTS amux_active_worker_handoff
 ON amux_thread_worker_handoffs(run_id) WHERE state <> 'cancelled';
 INSERT OR IGNORE INTO amux_go_migrations(version) VALUES(?)`, workerHandoffMigration)
	return err
}

const workerHandoffColumns = "operation_id,owner_json,generation,directory,request_json,state"

func scanWorkerHandoff(row *sql.Row) (*WorkerHandoff, error) {
	var handoff WorkerHandoff
	var owner, request string
	err := row.Scan(&handoff.OperationID, &owner, &handoff.Generation, &handoff.Directory, &request, &handoff.State)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(owner), &handoff.Owner); err != nil {
		return nil, err
	}
	handoff.Request = json.RawMessage(request)
	return &handoff, nil
}

// WorkerHandoff returns the current or completed barrier. Cancelled operations
// are retained internally so retries cannot recreate a cancelled intent.
func (s *Store) WorkerHandoff(ctx context.Context, runID string) (*WorkerHandoff, error) {
	return scanWorkerHandoff(s.db.QueryRowContext(ctx, "SELECT "+workerHandoffColumns+
		" FROM amux_thread_worker_handoffs WHERE run_id=? AND state<>'cancelled'", runID))
}

// StageWorkerHandoff commits the intent before acknowledging the provider.
// New prompts cannot start after this transaction. The running turn may
// record events and results and receive controls until the drain begins.
func (s *Store) StageWorkerHandoff(ctx context.Context, runID string, owner agent.Origin, generation int64, operationID, directory string, request json.RawMessage) error {
	request = bytes.TrimSpace(request)
	var compact bytes.Buffer
	if !canonicalUUID(operationID) || operationID == uuid.Nil.String() || generation < 1 ||
		!filepath.IsAbs(directory) || strings.ContainsRune(directory, 0) ||
		len(request) == 0 || len(request) > 64<<10 || request[0] != '{' || json.Compact(&compact, request) != nil {
		return ErrConversationInput
	}
	return s.mutateWorkerRun(ctx, runID, func(tx *sql.Tx, run *WorkerRun) error {
		if run.Owner != owner || run.ThreadGeneration != generation || run.PendingInstanceID != "" {
			return ErrConversationConflict
		}
		existing, err := scanWorkerHandoff(tx.QueryRowContext(ctx, "SELECT "+workerHandoffColumns+
			" FROM amux_thread_worker_handoffs WHERE run_id=? AND operation_id=?", runID, operationID))
		if err != nil {
			return err
		}
		if existing != nil {
			if existing.Owner != owner || existing.Generation != generation || existing.Directory != directory ||
				existing.State == workerHandoffCancelled || !bytes.Equal(existing.Request, compact.Bytes()) {
				return ErrConversationConflict
			}
			return nil
		}
		var occupied bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM amux_thread_worker_handoffs
 WHERE operation_id=? OR (run_id=? AND state<>'cancelled'))`, operationID, runID).Scan(&occupied); err != nil {
			return err
		}
		if occupied {
			return ErrConversationConflict
		}
		var claiming bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM amux_thread_worker_commands
 WHERE run_id=? AND local_state='claiming')`, runID).Scan(&claiming); err != nil {
			return err
		}
		if claiming {
			return ErrWorkerPromptClaimPending
		}
		encodedOwner, _ := json.Marshal(owner)
		_, err = tx.ExecContext(ctx, `INSERT INTO amux_thread_worker_handoffs
 (operation_id,run_id,owner_json,generation,directory,request_json,state) VALUES(?,?,?,?,?,?,'staged')`,
			operationID, runID, string(encodedOwner), generation, directory, compact.String())
		return err
	})
}

func (s *Store) mutateWorkerHandoff(ctx context.Context, runID string, owner agent.Origin, generation int64, operationID string,
	change func(*sql.Tx, *WorkerHandoff) error) (*WorkerHandoff, error) {
	var handoff *WorkerHandoff
	err := s.mutateWorkerRun(ctx, runID, func(tx *sql.Tx, run *WorkerRun) error {
		if run.Owner != owner || run.ThreadGeneration != generation || run.PendingInstanceID != "" {
			return ErrConversationConflict
		}
		var err error
		handoff, err = scanWorkerHandoff(tx.QueryRowContext(ctx, "SELECT "+workerHandoffColumns+
			" FROM amux_thread_worker_handoffs WHERE run_id=? AND operation_id=?", runID, operationID))
		if err != nil {
			return err
		}
		if handoff == nil || handoff.Owner != owner || handoff.Generation != generation {
			return ErrConversationConflict
		}
		return change(tx, handoff)
	})
	if err != nil {
		return nil, err
	}
	return handoff, nil
}

func setWorkerHandoffState(ctx context.Context, tx *sql.Tx, h *WorkerHandoff, state WorkerHandoffState) error {
	_, err := tx.ExecContext(ctx, "UPDATE amux_thread_worker_handoffs SET state=? WHERE operation_id=?", state, h.OperationID)
	if err == nil {
		h.State = state
	}
	return err
}

// BeginWorkerHandoffDrain fences event writes in the same serialized journal as
// the outbox. The worker calls it only after settling the current provider turn.
func (s *Store) BeginWorkerHandoffDrain(ctx context.Context, runID string, owner agent.Origin, generation int64, operationID string) (*WorkerHandoff, error) {
	return s.freezeWorkerHandoff(ctx, runID, owner, generation, operationID, false)
}

// RecoverWorkerHandoff closes a crashed turn and freezes the outbox. The caller
// must hold the run lease and have no live provider for this execution.
func (s *Store) RecoverWorkerHandoff(ctx context.Context, runID string, owner agent.Origin, generation int64, operationID string) (*WorkerHandoff, error) {
	return s.freezeWorkerHandoff(ctx, runID, owner, generation, operationID, true)
}

func (s *Store) freezeWorkerHandoff(ctx context.Context, runID string, owner agent.Origin, generation int64, operationID string, recoverTurn bool) (*WorkerHandoff, error) {
	return s.mutateWorkerHandoff(ctx, runID, owner, generation, operationID, func(tx *sql.Tx, h *WorkerHandoff) error {
		switch h.State {
		case WorkerHandoffFrozen, WorkerHandoffCompleted:
			return nil
		case WorkerHandoffStaged:
		default:
			return ErrConversationConflict
		}
		var started bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM amux_thread_worker_commands
 WHERE run_id=? AND local_state='started')`, runID).Scan(&started); err != nil {
			return err
		}
		if started && !recoverTurn {
			return ErrConversationConflict
		}
		if started {
			if _, err := tx.ExecContext(ctx, `INSERT INTO amux_thread_worker_outbox(run_id,kind,id,payload)
 SELECT run_id,'result',command_id,json_object('command_id',command_id,'state','interrupted')
 FROM amux_thread_worker_commands WHERE run_id=? AND local_state='started' ORDER BY sequence`, runID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "UPDATE amux_thread_worker_commands SET local_state='interrupted' WHERE run_id=? AND local_state='started'", runID); err != nil {
				return err
			}
		}
		return setWorkerHandoffState(ctx, tx, h, WorkerHandoffFrozen)
	})
}

// FinishWorkerHandoff retains the terminal fence after an acknowledged transfer.
func (s *Store) FinishWorkerHandoff(ctx context.Context, runID string, owner agent.Origin, generation int64, operationID string) error {
	_, err := s.mutateWorkerHandoff(ctx, runID, owner, generation, operationID, func(tx *sql.Tx, h *WorkerHandoff) error {
		if h.State == WorkerHandoffCompleted {
			return nil
		}
		if h.State != WorkerHandoffFrozen {
			return ErrConversationConflict
		}
		var pending bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM amux_thread_worker_outbox WHERE run_id=?)", runID).Scan(&pending); err != nil {
			return err
		}
		if pending {
			return ErrConversationConflict
		}
		return setWorkerHandoffState(ctx, tx, h, WorkerHandoffCompleted)
	})
	return err
}

// CancelWorkerHandoff releases a barrier only after a definite pre-transfer
// rejection. It cannot undo an acknowledged transfer.
func (s *Store) CancelWorkerHandoff(ctx context.Context, runID string, owner agent.Origin, generation int64, operationID string) error {
	_, err := s.mutateWorkerHandoff(ctx, runID, owner, generation, operationID, func(tx *sql.Tx, h *WorkerHandoff) error {
		switch h.State {
		case workerHandoffCancelled:
			return nil
		case WorkerHandoffStaged, WorkerHandoffFrozen:
			return setWorkerHandoffState(ctx, tx, h, workerHandoffCancelled)
		default:
			return ErrConversationConflict
		}
	})
	return err
}

func checkWorkerHandoffFence(ctx context.Context, tx *sql.Tx, runID string, allowStaged bool) error {
	var blocked bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM amux_thread_worker_handoffs
 WHERE run_id=? AND state<>'cancelled' AND (state<>'staged' OR NOT ?))`, runID, allowStaged).Scan(&blocked); err != nil {
		return err
	}
	if blocked {
		return ErrWorkerHandoffFrozen
	}
	return nil
}
