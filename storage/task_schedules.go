package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/google/uuid"
	projectid "github.com/nitecon/amux/identity/project"
)

const (
	taskSchedulesMigration        = 57
	taskScheduleHostnameMigration = 60
)

const (
	TaskScheduleStarted        = "started"
	TaskScheduleSkippedOverlap = "skipped_overlap"
	TaskScheduleMissed         = "missed"
	TaskScheduleFailed         = "failed"
)

var (
	ErrTaskScheduleInput    = errors.New("invalid task schedule")
	ErrTaskScheduleNotFound = errors.New("task schedule not found")
	ErrTaskScheduleExists   = errors.New("task schedule already exists")
)

// TaskSchedule is a saved project task that starts a new task at each cron
// occurrence. NextRunAt is null while the schedule is paused.
type TaskSchedule struct {
	ID            string   `json:"id"`
	ProjectIdent  string   `json:"project_ident"`
	Name          string   `json:"name"`
	Cron          string   `json:"cron"`
	Timezone      string   `json:"timezone"`
	Title         string   `json:"title"`
	Specification string   `json:"specification"`
	Labels        []string `json:"labels"`
	// Hostname names the only machine that may take the started tasks. Empty
	// leaves them to any eligible machine.
	Hostname   string  `json:"hostname"`
	Enabled    bool    `json:"enabled"`
	NextRunAt  *int64  `json:"next_run_at"`
	LastTaskID *string `json:"last_task_id"`
	CreatedAt  int64   `json:"created_at"`
	UpdatedAt  int64   `json:"updated_at"`
}

// TaskScheduleInput carries the operator-supplied definition of a schedule.
type TaskScheduleInput struct {
	Name          string   `json:"name"`
	Cron          string   `json:"cron"`
	Timezone      string   `json:"timezone"`
	Title         string   `json:"title"`
	Specification string   `json:"specification"`
	Labels        []string `json:"labels"`
	Hostname      string   `json:"hostname,omitempty"`
}

// TaskScheduleUpdate changes the supplied fields of a schedule and leaves the
// others as they are.
type TaskScheduleUpdate struct {
	Cron          *string   `json:"cron,omitempty"`
	Timezone      *string   `json:"timezone,omitempty"`
	Title         *string   `json:"title,omitempty"`
	Specification *string   `json:"specification,omitempty"`
	Labels        *[]string `json:"labels,omitempty"`
	Hostname      *string   `json:"hostname,omitempty"`
	Enabled       *bool     `json:"enabled,omitempty"`
}

// TaskScheduleRun records the outcome of one observed occurrence. TaskID and
// TaskStatus are set for started runs.
type TaskScheduleRun struct {
	ScheduleID   string  `json:"schedule_id"`
	ProjectIdent string  `json:"project_ident"`
	Name         string  `json:"name"`
	ScheduledFor int64   `json:"scheduled_for"`
	RecordedAt   int64   `json:"recorded_at"`
	Outcome      string  `json:"outcome"`
	TaskID       *string `json:"task_id"`
	TaskStatus   *string `json:"task_status"`
	Detail       *string `json:"detail"`
}

func migrateTaskSchedules(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS task_schedules (
 id TEXT PRIMARY KEY,
 project_ident TEXT NOT NULL REFERENCES projects(ident) ON DELETE CASCADE,
 name TEXT NOT NULL, cron TEXT NOT NULL, timezone TEXT NOT NULL,
 title TEXT NOT NULL, specification TEXT NOT NULL, labels TEXT NOT NULL DEFAULT '[]',
 enabled INTEGER NOT NULL DEFAULT 1, next_run_at INTEGER NOT NULL, last_task_id TEXT,
 created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL,
 UNIQUE(project_ident,name));
 CREATE INDEX IF NOT EXISTS idx_task_schedules_due ON task_schedules(next_run_at) WHERE enabled=1;
 CREATE TABLE IF NOT EXISTS task_schedule_runs (
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 schedule_id TEXT NOT NULL REFERENCES task_schedules(id) ON DELETE CASCADE,
 scheduled_for INTEGER NOT NULL, recorded_at INTEGER NOT NULL,
 outcome TEXT NOT NULL CHECK(outcome IN ('started','skipped_overlap','missed','failed')),
 task_id TEXT, detail TEXT);
 CREATE INDEX IF NOT EXISTS idx_task_schedule_runs_schedule ON task_schedule_runs(schedule_id,id);
 INSERT OR IGNORE INTO amux_go_migrations(version) VALUES(?)`, taskSchedulesMigration)
	return err
}

// migrateTaskScheduleHostname adds the optional target machine. Existing
// schedules keep running on any machine.
func migrateTaskScheduleHostname(ctx context.Context, tx *sql.Tx) error {
	found, err := sqliteTableHasColumn(ctx, tx, "task_schedules", "hostname")
	if err != nil {
		return err
	}
	if !found {
		if _, err := tx.ExecContext(ctx, "ALTER TABLE task_schedules ADD COLUMN hostname TEXT NOT NULL DEFAULT ''"); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, "INSERT OR IGNORE INTO amux_go_migrations(version) VALUES(?)", taskScheduleHostnameMigration)
	return err
}

const taskScheduleColumns = `id,project_ident,name,cron,timezone,title,specification,labels,hostname,enabled,next_run_at,last_task_id,created_at,updated_at`

func scanTaskSchedule(row scanner) (*TaskSchedule, error) {
	var schedule TaskSchedule
	var labels string
	var next int64
	err := row.Scan(&schedule.ID, &schedule.ProjectIdent, &schedule.Name, &schedule.Cron, &schedule.Timezone, &schedule.Title,
		&schedule.Specification, &labels, &schedule.Hostname, &schedule.Enabled, &next, &schedule.LastTaskID, &schedule.CreatedAt, &schedule.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(labels), &schedule.Labels); err != nil || schedule.Labels == nil {
		schedule.Labels = []string{}
	}
	if schedule.Enabled {
		schedule.NextRunAt = &next
	}
	return &schedule, nil
}

// CreateTaskSchedule persists a prepared schedule and its first occurrence.
// An existing name is never replaced.
func (s *Store) CreateTaskSchedule(ctx context.Context, project string, input TaskScheduleInput, nowMS, next int64) (*TaskSchedule, error) {
	project = projectid.NormalizeIdent(project)
	labels, err := json.Marshal(input.Labels)
	if err != nil {
		return nil, err
	}
	id, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	found, err := getProject(ctx, tx, project)
	if err != nil {
		return nil, err
	}
	if found == nil {
		return nil, ErrTaskScheduleNotFound
	}
	existing, err := scanTaskSchedule(tx.QueryRowContext(ctx, "SELECT "+taskScheduleColumns+" FROM task_schedules WHERE project_ident=? AND name=?", project, input.Name))
	if err != nil {
		return nil, err
	}
	if existing != nil {
		return nil, ErrTaskScheduleExists
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO task_schedules(id,project_ident,name,cron,timezone,title,specification,labels,hostname,enabled,next_run_at,created_at,updated_at)
 VALUES(?,?,?,?,?,?,?,?,?,1,?,?,?)`, id.String(), project, input.Name, input.Cron, input.Timezone, input.Title, input.Specification, string(labels), input.Hostname, next, nowMS, nowMS); err != nil {
		return nil, err
	}
	schedule, err := scanTaskSchedule(tx.QueryRowContext(ctx, "SELECT "+taskScheduleColumns+" FROM task_schedules WHERE id=?", id.String()))
	if err != nil {
		return nil, err
	}
	return schedule, tx.Commit()
}

func (s *Store) TaskSchedules(ctx context.Context, project string) ([]TaskSchedule, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+taskScheduleColumns+" FROM task_schedules WHERE project_ident=? ORDER BY name", projectid.NormalizeIdent(project))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	schedules := []TaskSchedule{}
	for rows.Next() {
		schedule, err := scanTaskSchedule(rows)
		if err != nil {
			return nil, err
		}
		schedules = append(schedules, *schedule)
	}
	return schedules, rows.Err()
}

// DeleteTaskSchedule removes a schedule and its run records. Tasks it started
// are kept.
func (s *Store) DeleteTaskSchedule(ctx context.Context, project, name string) error {
	result, err := s.db.ExecContext(ctx, "DELETE FROM task_schedules WHERE project_ident=? AND name=?", projectid.NormalizeIdent(project), name)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return ErrTaskScheduleNotFound
	}
	return nil
}

// TaskScheduleRuns lists the newest recorded occurrences with the current
// status of each started task.
func (s *Store) TaskScheduleRuns(ctx context.Context, project, name string, limit int) ([]TaskScheduleRun, error) {
	project = projectid.NormalizeIdent(project)
	var id string
	err := s.db.QueryRowContext(ctx, "SELECT id FROM task_schedules WHERE project_ident=? AND name=?", project, name).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrTaskScheduleNotFound
	}
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT r.scheduled_for,r.recorded_at,r.outcome,r.task_id,t.status,r.detail
 FROM task_schedule_runs r LEFT JOIN tasks t ON t.id=r.task_id WHERE r.schedule_id=? ORDER BY r.id DESC LIMIT ?`, id, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	runs := []TaskScheduleRun{}
	for rows.Next() {
		run := TaskScheduleRun{ScheduleID: id, ProjectIdent: project, Name: name}
		if err := rows.Scan(&run.ScheduledFor, &run.RecordedAt, &run.Outcome, &run.TaskID, &run.TaskStatus, &run.Detail); err != nil {
			return nil, err
		}
		runs = append(runs, run)
	}
	return runs, rows.Err()
}

// DueTaskScheduleIDs lists enabled schedules with a cursor at or before nowMS.
func (s *Store) DueTaskScheduleIDs(ctx context.Context, nowMS int64, limit int) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT id FROM task_schedules WHERE enabled=1 AND next_run_at<=? ORDER BY next_run_at,id LIMIT ?", nowMS, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// TaskScheduleTx provides transaction-scoped reads and writes for schedules.
type TaskScheduleTx struct {
	tx *sql.Tx
}

func (s *Store) BeginTaskScheduleTx(ctx context.Context) (*TaskScheduleTx, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	return &TaskScheduleTx{tx: tx}, nil
}

func (t *TaskScheduleTx) Rollback() error { return t.tx.Rollback() }

func (t *TaskScheduleTx) Commit() error { return t.tx.Commit() }

func (t *TaskScheduleTx) Schedule(ctx context.Context, id string) (*TaskSchedule, error) {
	return scanTaskSchedule(t.tx.QueryRowContext(ctx, "SELECT "+taskScheduleColumns+" FROM task_schedules WHERE id=?", id))
}

func (t *TaskScheduleTx) ScheduleByName(ctx context.Context, project, name string) (*TaskSchedule, error) {
	return scanTaskSchedule(t.tx.QueryRowContext(ctx, "SELECT "+taskScheduleColumns+" FROM task_schedules WHERE project_ident=? AND name=?", projectid.NormalizeIdent(project), name))
}

// Update replaces the definition of a schedule. A nil next keeps its cursor.
func (t *TaskScheduleTx) Update(ctx context.Context, id string, input TaskScheduleInput, enabled bool, nowMS int64, next *int64) error {
	labels, err := json.Marshal(input.Labels)
	if err != nil {
		return err
	}
	_, err = t.tx.ExecContext(ctx, `UPDATE task_schedules SET cron=?,timezone=?,title=?,specification=?,labels=?,hostname=?,enabled=?,
 next_run_at=COALESCE(?,next_run_at),updated_at=? WHERE id=?`,
		input.Cron, input.Timezone, input.Title, input.Specification, string(labels), input.Hostname, enabled, next, nowMS, id)
	return err
}

func (t *TaskScheduleTx) Project(ctx context.Context, ident string) (*Project, error) {
	return getProject(ctx, t.tx, ident)
}

func (t *TaskScheduleTx) TaskStatus(ctx context.Context, id string) (string, error) {
	var status string
	err := t.tx.QueryRowContext(ctx, "SELECT status FROM tasks WHERE id=?", id).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return status, err
}

// InsertTask protects the enclosing transaction from a partial insert.
// The second error reports a failure of the transaction itself.
func (t *TaskScheduleTx) InsertTask(ctx context.Context, input TaskInsert, route TaskRouting) (task *Task, insertErr, txErr error) {
	routing, err := json.Marshal(route)
	if err != nil {
		return nil, err, nil
	}
	if _, err := t.tx.ExecContext(ctx, "SAVEPOINT scheduled_task"); err != nil {
		return nil, nil, err
	}
	if _, err := t.tx.ExecContext(ctx, "UPDATE task_mutation_context SET origin_json=NULL WHERE id=1"); err != nil {
		return nil, nil, err
	}
	id, insertErr := persistTaskRow(ctx, t.tx, input, "general", nil, string(routing), nil, nil, nil)
	if insertErr == nil {
		task, insertErr = readTask(ctx, t.tx, input.Project, id)
	}
	if insertErr == nil && task == nil {
		insertErr = ErrTaskNotFound
	}
	if insertErr != nil {
		_, txErr = t.tx.ExecContext(ctx, "ROLLBACK TO scheduled_task; RELEASE scheduled_task")
		return nil, insertErr, txErr
	}
	_, txErr = t.tx.ExecContext(ctx, "RELEASE scheduled_task")
	return task, nil, txErr
}

func (t *TaskScheduleTx) InsertRun(ctx context.Context, run TaskScheduleRun) error {
	_, err := t.tx.ExecContext(ctx, "INSERT INTO task_schedule_runs(schedule_id,scheduled_for,recorded_at,outcome,task_id,detail) VALUES(?,?,?,?,?,?)",
		run.ScheduleID, run.ScheduledFor, run.RecordedAt, run.Outcome, run.TaskID, run.Detail)
	return err
}

func (t *TaskScheduleTx) PruneRuns(ctx context.Context, id string, keep int) error {
	_, err := t.tx.ExecContext(ctx, `DELETE FROM task_schedule_runs WHERE schedule_id=? AND id<=
 (SELECT id FROM task_schedule_runs WHERE schedule_id=? ORDER BY id DESC LIMIT 1 OFFSET ?)`, id, id, keep)
	return err
}

func (t *TaskScheduleTx) Advance(ctx context.Context, id string, next int64, taskID *string) error {
	_, err := t.tx.ExecContext(ctx, "UPDATE task_schedules SET next_run_at=?,last_task_id=COALESCE(?,last_task_id) WHERE id=?", next, taskID, id)
	return err
}
