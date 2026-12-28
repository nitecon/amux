package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/worker/identity/agent"
)

var (
	ErrWorkerPoolInput    = errors.New("invalid worker pool input")
	ErrWorkerPoolConflict = errors.New("worker pool state conflict")
	ErrWorkerPoolNotFound = errors.New("worker pool not found")
)

type WorkerPool struct {
	ID        string   `json:"id"`
	Server    string   `json:"server"`
	Project   string   `json:"project"`
	Directory string   `json:"directory"`
	Provider  string   `json:"provider"`
	OS        string   `json:"os"`
	Command   []string `json:"command,omitempty"`
	Goal      *string  `json:"goal,omitempty"`
}

type WorkerPoolSlot struct {
	ID             string       `json:"id"`
	PoolID         string       `json:"pool_id"`
	Owner          agent.Origin `json:"owner"`
	RunID          string       `json:"run_id,omitempty"`
	ReportSequence int64        `json:"report_sequence"`
	LastActivityAt int64        `json:"last_activity_at"`
}

func migrateWorkerPool(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS amux_worker_pools(
 id TEXT PRIMARY KEY,server TEXT NOT NULL,project TEXT NOT NULL,directory TEXT NOT NULL,
 provider TEXT NOT NULL,os TEXT NOT NULL,command_json TEXT NOT NULL,slot_count INTEGER NOT NULL);
 CREATE TABLE IF NOT EXISTS amux_worker_pool_slots(
 id TEXT PRIMARY KEY,pool_id TEXT NOT NULL REFERENCES amux_worker_pools(id) ON DELETE CASCADE,
 owner_json TEXT NOT NULL,run_id TEXT NOT NULL DEFAULT '',report_sequence INTEGER NOT NULL DEFAULT 0,
 last_activity_at INTEGER NOT NULL);
 CREATE UNIQUE INDEX IF NOT EXISTS amux_worker_pool_slot_run ON amux_worker_pool_slots(run_id) WHERE run_id!='';
 CREATE INDEX IF NOT EXISTS amux_worker_pool_slots_pool ON amux_worker_pool_slots(pool_id,id);
 INSERT OR IGNORE INTO amux_go_migrations(version) VALUES(11);`)
	return err
}

func localWorkerOS() string {
	switch runtime.GOOS {
	case "darwin":
		return "macos"
	default:
		return runtime.GOOS
	}
}

func validateWorkerPool(pool WorkerPool) error {
	if _, err := uuid.Parse(pool.ID); err != nil {
		return fmt.Errorf("%w: pool ID must be a UUID", ErrWorkerPoolInput)
	}
	if !validWorkerPoolServer(pool.Server) || strings.TrimSpace(pool.Project) == "" || !filepath.IsAbs(pool.Directory) || filepath.Clean(pool.Directory) != pool.Directory {
		return fmt.Errorf("%w: server, project and an absolute checkout directory are required", ErrWorkerPoolInput)
	}
	info, err := os.Stat(pool.Directory)
	if err != nil || !info.IsDir() {
		return fmt.Errorf("%w: checkout directory must exist", ErrWorkerPoolInput)
	}
	if pool.Provider != "codex" && pool.Provider != "claude" && pool.Provider != "antigravity" {
		return fmt.Errorf("%w: unsupported provider", ErrWorkerPoolInput)
	}
	if pool.OS != "linux" && pool.OS != "windows" && pool.OS != "macos" || pool.OS != localWorkerOS() {
		return fmt.Errorf("%w: worker pool OS must match this host", ErrWorkerPoolInput)
	}
	command, err := json.Marshal(pool.Command)
	if err != nil || len(pool.Command) > 64 || len(command) > 65536 || len(pool.Command) > 0 && pool.Command[0] == "" {
		return fmt.Errorf("%w: invalid worker command", ErrWorkerPoolInput)
	}
	return nil
}

func validWorkerPoolServer(raw string) bool {
	u, err := ParseGatewayOrigin(raw)
	if err != nil || u.Hostname() == "" || u.ForceQuery || u.Path != "" || u.RawPath != "" || u.Opaque != "" {
		return false
	}
	if port := u.Port(); port != "" {
		value, err := strconv.Atoi(port)
		if err != nil || value < 1 || value > 65535 {
			return false
		}
	}
	return true
}

func (s *Store) CreateWorkerPool(ctx context.Context, pool WorkerPool) (*WorkerPool, error) {
	pool.Project = projectid.NormalizeIdent(pool.Project)
	goal, err := NormalizeTaskGoal(pool.Goal)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrWorkerPoolInput, err)
	}
	pool.Goal = goal
	if err := validateWorkerPool(pool); err != nil {
		return nil, err
	}
	checkout, err := projectid.Resolve(ctx, pool.Directory)
	if err != nil {
		return nil, fmt.Errorf("resolve worker pool checkout: %w", err)
	}
	if checkout.Upstream != "" {
		pool.Directory = checkout.Directory
	}
	command, _ := json.Marshal(pool.Command)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `INSERT INTO amux_worker_pools(id,server,project,directory,provider,os,command_json,slot_count,goal) VALUES(?,?,?,?,?,?,?,1,?)`, pool.ID, pool.Server, pool.Project, pool.Directory, pool.Provider, pool.OS, string(command), nullableString(pool.Goal))
	if err != nil {
		return nil, err
	}
	if _, err = insertWorkerPoolSlot(ctx, tx, pool); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return readWorkerPool(ctx, s.db, pool.ID)
}

// insertWorkerPoolSlot saves an idle slot offering a session no task has used.
func insertWorkerPoolSlot(ctx context.Context, tx *sql.Tx, pool WorkerPool) (*WorkerPoolSlot, error) {
	slot := WorkerPoolSlot{ID: uuid.NewString(), PoolID: pool.ID, LastActivityAt: time.Now().UnixMilli(),
		Owner: agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: pool.Provider, OS: pool.OS}}
	owner, _ := json.Marshal(slot.Owner)
	_, err := tx.ExecContext(ctx, `INSERT INTO amux_worker_pool_slots(id,pool_id,owner_json,last_activity_at) VALUES(?,?,?,?)`, slot.ID, slot.PoolID, string(owner), slot.LastActivityAt)
	return &slot, err
}

// AddWorkerPoolSlot saves another idle slot. A pool creates one whenever its
// idle slot takes work, so it always offers a new session.
func (s *Store) AddWorkerPoolSlot(ctx context.Context, poolID string) (*WorkerPoolSlot, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	pool, err := readWorkerPool(ctx, tx, poolID)
	if err != nil {
		return nil, err
	}
	slot, err := insertWorkerPoolSlot(ctx, tx, *pool)
	if err != nil {
		return nil, err
	}
	return slot, tx.Commit()
}

// RemoveWorkerPoolSlot deletes a slot that has no attached run.
func (s *Store) RemoveWorkerPoolSlot(ctx context.Context, poolID, slotID string) error {
	result, err := s.db.ExecContext(ctx, "DELETE FROM amux_worker_pool_slots WHERE pool_id=? AND id=? AND run_id=''", poolID, slotID)
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err == nil && changed != 1 {
		return ErrWorkerPoolConflict
	}
	return err
}

// DropWorkerPoolSlot deletes a slot the gateway rejected, with or without a run.
// The run itself stays in the journal.
func (s *Store) DropWorkerPoolSlot(ctx context.Context, poolID, slotID string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM amux_worker_pool_slots WHERE pool_id=? AND id=?", poolID, slotID)
	return err
}

// ActiveWorkerPoolRuns counts the slots of every pool bound to this gateway
// that have an attached run, leaving out one slot.
func (s *Store) ActiveWorkerPoolRuns(ctx context.Context, endpoint, exceptSlotID string) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM amux_worker_pool_slots slot JOIN amux_worker_pools pool ON pool.id=slot.pool_id
 WHERE pool.server=? AND slot.run_id!='' AND slot.id!=?`, endpoint, exceptSlotID).Scan(&count)
	return count, err
}

func readWorkerPool(ctx context.Context, q queryer, id string) (*WorkerPool, error) {
	var pool WorkerPool
	var command string
	var goal sql.NullString
	err := q.QueryRowContext(ctx, `SELECT id,server,project,directory,provider,os,command_json,goal FROM amux_worker_pools WHERE id=?`, id).Scan(&pool.ID, &pool.Server, &pool.Project, &pool.Directory, &pool.Provider, &pool.OS, &command, &goal)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrWorkerPoolNotFound
	}
	if err != nil {
		return nil, err
	}
	if err = json.Unmarshal([]byte(command), &pool.Command); err != nil {
		return nil, err
	}
	pool.Goal = optionalSQLString(goal)
	return &pool, nil
}

// WorkerPools lists the durable pools bound to this gateway.
func (s *Store) WorkerPools(ctx context.Context, endpoint string) ([]WorkerPool, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT id FROM amux_worker_pools WHERE server=? ORDER BY project,directory,id", endpoint)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	pools := make([]WorkerPool, 0, len(ids))
	for _, id := range ids {
		pool, err := s.WorkerPool(ctx, id)
		if err != nil {
			return nil, err
		}
		pools = append(pools, *pool)
	}
	return pools, nil
}

func (s *Store) WorkerPool(ctx context.Context, id string) (*WorkerPool, error) {
	return readWorkerPool(ctx, s.db, id)
}

const workerPoolSlotFields = "id,pool_id,owner_json,run_id,report_sequence,last_activity_at"

func scanWorkerPoolSlot(row interface{ Scan(...any) error }) (*WorkerPoolSlot, error) {
	var slot WorkerPoolSlot
	var owner string
	err := row.Scan(&slot.ID, &slot.PoolID, &owner, &slot.RunID, &slot.ReportSequence, &slot.LastActivityAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrWorkerPoolNotFound
	}
	if err != nil {
		return nil, err
	}
	err = json.Unmarshal([]byte(owner), &slot.Owner)
	return &slot, err
}

func readWorkerPoolSlot(ctx context.Context, q queryer, poolID, slotID string) (*WorkerPoolSlot, error) {
	return scanWorkerPoolSlot(q.QueryRowContext(ctx, "SELECT "+workerPoolSlotFields+" FROM amux_worker_pool_slots slot WHERE pool_id=? AND id=?", poolID, slotID))
}

func (s *Store) WorkerPoolSlots(ctx context.Context, poolID string) ([]WorkerPoolSlot, error) {
	if _, err := readWorkerPool(ctx, s.db, poolID); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, "SELECT "+workerPoolSlotFields+" FROM amux_worker_pool_slots slot WHERE pool_id=? ORDER BY id", poolID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []WorkerPoolSlot{}
	for rows.Next() {
		slot, err := scanWorkerPoolSlot(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, *slot)
	}
	return result, rows.Err()
}

// RotateInactiveWorkerSlot gives an idle slot a new session. It never replaces the session of an attached run.
func (s *Store) RotateInactiveWorkerSlot(ctx context.Context, poolID, slotID string, previous agent.Origin) error {
	current := previous
	current.SessionID, current.InstanceID = uuid.NewString(), uuid.NewString()
	return s.SetInactiveWorkerSlotOwner(ctx, poolID, slotID, previous, current)
}

// SetInactiveWorkerSlotOwner gives an idle slot the session it runs as next. It
// never replaces the session of an attached run.
func (s *Store) SetInactiveWorkerSlotOwner(ctx context.Context, poolID, slotID string, previous, current agent.Origin) error {
	expected, _ := json.Marshal(previous)
	replacement, _ := json.Marshal(current)
	result, err := s.db.ExecContext(ctx, `UPDATE amux_worker_pool_slots SET owner_json=?
 WHERE pool_id=? AND id=? AND run_id='' AND owner_json=?`, string(replacement), poolID, slotID, string(expected))
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err == nil && changed != 1 {
		return ErrWorkerPoolConflict
	}
	return err
}

func (s *Store) NextWorkerPoolReport(ctx context.Context, poolID, slotID string) (*WorkerPoolSlot, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	slot, err := readWorkerPoolSlot(ctx, tx, poolID, slotID)
	if err != nil {
		return nil, err
	}
	if slot.RunID != "" {
		run, err := readWorkerRun(ctx, tx, slot.RunID)
		if errors.Is(err, ErrConversationNotFound) {
			return nil, ErrWorkerPoolConflict
		}
		if err != nil {
			return nil, err
		}
		slot.Owner = run.Owner
	}
	if slot.ReportSequence == 1<<63-1 {
		return nil, ErrWorkerPoolConflict
	}
	slot.ReportSequence++
	owner, _ := json.Marshal(slot.Owner)
	if _, err = tx.ExecContext(ctx, `UPDATE amux_worker_pool_slots SET owner_json=?,report_sequence=? WHERE pool_id=? AND id=?`, string(owner), slot.ReportSequence, poolID, slotID); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return slot, nil
}

// AdoptIdleFollowUpOwner records a resumed run's exact owner on its idle slot.
func (s *Store) AdoptIdleFollowUpOwner(ctx context.Context, poolID, slotID, runID string, expectedOwner, owner agent.Origin) error {
	return s.adoptSavedPoolRun(ctx, poolID, slotID, runID, expectedOwner, owner, "")
}

// ResumeWaitingPoolRun attaches the saved journal before restarting an answered task.
func (s *Store) ResumeWaitingPoolRun(ctx context.Context, poolID, slotID, runID string, expectedOwner, owner agent.Origin) error {
	return s.adoptSavedPoolRun(ctx, poolID, slotID, runID, expectedOwner, owner, runID)
}

func (s *Store) adoptSavedPoolRun(ctx context.Context, poolID, slotID, runID string, expectedOwner, owner agent.Origin, activeRunID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	pool, err := readWorkerPool(ctx, tx, poolID)
	if err != nil {
		return err
	}
	slot, err := readWorkerPoolSlot(ctx, tx, poolID, slotID)
	if err != nil {
		return err
	}
	run, err := readWorkerRun(ctx, tx, runID)
	if err != nil {
		return err
	}
	if slot.RunID != "" || slot.Owner != expectedOwner || run.Owner != owner || run.PendingInstanceID != "" || run.NativeSessionID == "" || slot.Owner.SessionID != owner.SessionID || slot.Owner.Provider != owner.Provider || slot.Owner.OS != owner.OS || !sameWorkerPoolRunConfig(pool, *run) {
		return ErrWorkerPoolConflict
	}
	previous, _ := json.Marshal(expectedOwner)
	next, _ := json.Marshal(owner)
	result, err := tx.ExecContext(ctx, `UPDATE amux_worker_pool_slots SET owner_json=?,run_id=? WHERE pool_id=? AND id=? AND run_id='' AND owner_json=?`, string(next), activeRunID, poolID, slotID, string(previous))
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if changed != 1 {
		return ErrWorkerPoolConflict
	}
	return tx.Commit()
}

// ClearMissingWorkerPoolRun saves a replacement owner only while the expected
// slot still references a run absent from the current journal.
func (s *Store) ClearMissingWorkerPoolRun(ctx context.Context, poolID, slotID, runID string, owner agent.Origin) error {
	encoded, err := json.Marshal(owner)
	if err != nil {
		return err
	}
	result, err := s.db.ExecContext(ctx, `UPDATE amux_worker_pool_slots SET run_id='',owner_json=?
 WHERE pool_id=? AND id=? AND run_id=? AND run_id!=''
 AND NOT EXISTS(SELECT 1 FROM amux_thread_worker_runs WHERE id=amux_worker_pool_slots.run_id)`, string(encoded), poolID, slotID, runID)
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err == nil && changed != 1 {
		return ErrWorkerPoolConflict
	}
	return err
}

func sameWorkerPoolRunConfig(pool *WorkerPool, run WorkerRun) bool {
	return run.Server == pool.Server && run.Project == pool.Project && run.Directory == pool.Directory && run.Owner.Provider == pool.Provider && run.Owner.OS == pool.OS && slices.Equal(run.Command, pool.Command) && sameOptionalString(run.Goal, pool.Goal)
}

func sameWorkerRunConfig(a, b WorkerRun) bool {
	return a.ID == b.ID && a.Server == b.Server && a.Project == b.Project && a.ConversationID == b.ConversationID && a.Directory == b.Directory && a.Owner.SessionID == b.Owner.SessionID && a.Owner.Provider == b.Owner.Provider && a.Owner.OS == b.Owner.OS && slices.Equal(a.Command, b.Command) && sameOptionalString(a.Goal, b.Goal)
}

func (s *Store) AttachWorkerPoolRun(ctx context.Context, poolID, slotID string, run WorkerRun) error {
	goal, err := NormalizeTaskGoal(run.Goal)
	if err != nil {
		return fmt.Errorf("%w: invalid run goal", ErrWorkerPoolInput)
	}
	run.Goal = goal
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	pool, err := readWorkerPool(ctx, tx, poolID)
	if err != nil {
		return err
	}
	slot, err := readWorkerPoolSlot(ctx, tx, poolID, slotID)
	if err != nil {
		return err
	}
	if !sameWorkerPoolRunConfig(pool, run) {
		return ErrWorkerPoolConflict
	}
	if _, err = uuid.Parse(run.ID); err != nil {
		return ErrWorkerPoolInput
	}
	if slot.RunID != "" {
		if slot.RunID != run.ID {
			return ErrWorkerPoolConflict
		}
		saved, err := readWorkerRun(ctx, tx, run.ID)
		if err != nil || !sameWorkerRunConfig(*saved, run) {
			return ErrWorkerPoolConflict
		}
		return tx.Commit()
	}
	if run.Owner != slot.Owner {
		return ErrWorkerPoolConflict
	}
	// The gateway can reassign the same conversation to this stable session
	// after a completed turn, retaining its provider session. Progress remains
	// local to the new run and must start empty.
	if run.PendingInstanceID != "" || run.CommandCursor != 0 || run.EventCursor != 0 || run.OutboxCursor != 0 {
		return ErrWorkerPoolInput
	}
	if _, err = readWorkerRun(ctx, tx, run.ID); err == nil {
		return ErrWorkerPoolConflict
	} else if !errors.Is(err, ErrConversationNotFound) {
		return err
	}
	if err = insertWorkerRun(ctx, tx, run); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `UPDATE amux_worker_pool_slots SET run_id=? WHERE pool_id=? AND id=? AND run_id=''`, run.ID, poolID, slotID)
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if changed != 1 {
		return ErrWorkerPoolConflict
	}
	return tx.Commit()
}

func (s *Store) FinishWorkerPoolRun(ctx context.Context, poolID, slotID, runID string, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	slot, err := readWorkerPoolSlot(ctx, tx, poolID, slotID)
	if err != nil {
		return err
	}
	if slot.RunID != runID || runID == "" {
		return ErrWorkerPoolConflict
	}
	run, err := readWorkerRun(ctx, tx, runID)
	if errors.Is(err, ErrConversationNotFound) {
		return ErrWorkerPoolConflict
	}
	if err != nil {
		return err
	}
	// The run's session belongs to its task. The slot continues as a new one.
	next := run.Owner
	next.SessionID, next.InstanceID = uuid.NewString(), uuid.NewString()
	owner, _ := json.Marshal(next)
	_, err = tx.ExecContext(ctx, `UPDATE amux_worker_pool_slots SET owner_json=?,run_id='',last_activity_at=? WHERE pool_id=? AND id=? AND run_id=?`, string(owner), now.UnixMilli(), poolID, slotID, runID)
	if err != nil {
		return err
	}
	return tx.Commit()
}

// HostParkedWorkerRun moves an idle slot onto the session of a saved run, so
// the task agent that owns the run can continue on it. owner is that session's
// execution to continue as. Each session runs on one slot at a time.
func (s *Store) HostParkedWorkerRun(ctx context.Context, poolID, slotID, runID string, expected, owner agent.Origin) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	pool, err := readWorkerPool(ctx, tx, poolID)
	if err != nil {
		return err
	}
	slot, err := readWorkerPoolSlot(ctx, tx, poolID, slotID)
	if err != nil {
		return err
	}
	run, err := readWorkerRun(ctx, tx, runID)
	if err != nil {
		return err
	}
	var hosted bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM amux_worker_pool_slots
 WHERE run_id=? OR json_extract(owner_json,'$.session_id')=?)`, runID, run.Owner.SessionID).Scan(&hosted); err != nil {
		return err
	}
	if hosted || slot.RunID != "" || slot.Owner != expected || !sameWorkerPoolRunConfig(pool, *run) ||
		owner.SessionID != run.Owner.SessionID || owner.Provider != run.Owner.Provider || owner.OS != run.Owner.OS {
		return ErrWorkerPoolConflict
	}
	encoded, _ := json.Marshal(owner)
	if _, err := tx.ExecContext(ctx, "UPDATE amux_worker_pool_slots SET owner_json=? WHERE pool_id=? AND id=?", string(encoded), poolID, slotID); err != nil {
		return err
	}
	return tx.Commit()
}

// WorkerSessionUsed reports whether a session already has a saved run.
func (s *Store) WorkerSessionUsed(ctx context.Context, session string) (bool, error) {
	var used bool
	err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM amux_thread_worker_runs WHERE json_extract(owner_json,'$.session_id')=?)", session).Scan(&used)
	return used, err
}

// WorkerPoolChat is the pool's persistent chat session and its report sequence.
type WorkerPoolChat struct {
	Owner          agent.Origin `json:"owner"`
	ReportSequence int64        `json:"report_sequence"`
}

// WorkerPoolChat reads the saved chat session. The owner is empty until the
// pool has reported it once.
func (s *Store) WorkerPoolChat(ctx context.Context, poolID string) (WorkerPoolChat, error) {
	id, err := s.WorkerPoolChatID(ctx, poolID)
	if err != nil {
		return WorkerPoolChat{}, err
	}
	return readWorkerPoolChat(ctx, s.db, id)
}

// WorkerPoolChatID returns the first pool created for this gateway, project and
// provider in the machine journal. Later pools share its session and sequence.
func (s *Store) WorkerPoolChatID(ctx context.Context, poolID string) (string, error) {
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT p.id FROM amux_worker_pools p JOIN amux_worker_pools requested
 ON p.server=requested.server AND p.project=requested.project AND p.provider=requested.provider
 WHERE requested.id=? ORDER BY p.rowid LIMIT 1`, poolID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrWorkerPoolNotFound
	}
	return id, err
}

// LockWorkerPoolChat holds the shared report source until its heartbeat stops.
// A nil file and nil error mean another pool holds the lock.
func (s *Store) LockWorkerPoolChat(id string) (*os.File, error) {
	if _, err := uuid.Parse(id); err != nil {
		return nil, ErrWorkerPoolInput
	}
	file, err := lockPairingFile(s.path + "." + id + ".chat.lock")
	if fileLockBusy(err) {
		return nil, nil
	}
	return file, err
}

func readWorkerPoolChat(ctx context.Context, q queryer, poolID string) (WorkerPoolChat, error) {
	var chat WorkerPoolChat
	var owner string
	err := q.QueryRowContext(ctx, "SELECT chat_owner_json,chat_report_sequence FROM amux_worker_pools WHERE id=?", poolID).Scan(&owner, &chat.ReportSequence)
	if errors.Is(err, sql.ErrNoRows) {
		return chat, ErrWorkerPoolNotFound
	}
	if err != nil || owner == "" {
		return chat, err
	}
	return chat, json.Unmarshal([]byte(owner), &chat.Owner)
}

// NextWorkerPoolChatReport allocates the next presence sequence for the chat
// session, creating the session on first use. With rotate set it starts a new
// session, which the gateway attaches to the same chat agent.
func (s *Store) NextWorkerPoolChatReport(ctx context.Context, poolID string, rotate bool) (WorkerPoolChat, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return WorkerPoolChat{}, err
	}
	defer tx.Rollback()
	pool, err := readWorkerPool(ctx, tx, poolID)
	if err != nil {
		return WorkerPoolChat{}, err
	}
	chat, err := readWorkerPoolChat(ctx, tx, poolID)
	if err != nil {
		return WorkerPoolChat{}, err
	}
	if rotate || chat.Owner.SessionID == "" {
		chat.Owner = agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: pool.Provider, OS: pool.OS}
	}
	if chat.ReportSequence == 1<<63-1 {
		return WorkerPoolChat{}, ErrWorkerPoolConflict
	}
	chat.ReportSequence++
	owner, _ := json.Marshal(chat.Owner)
	if _, err := tx.ExecContext(ctx, "UPDATE amux_worker_pools SET chat_owner_json=?,chat_report_sequence=? WHERE id=?", string(owner), chat.ReportSequence, poolID); err != nil {
		return WorkerPoolChat{}, err
	}
	return chat, tx.Commit()
}
