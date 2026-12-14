package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	_ "time/tzdata" // Schedules name IANA zones on hosts without a zone database.

	"github.com/google/uuid"
	"github.com/nitecon/amux/identity/agent"
	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/taskplatform"
	"github.com/robfig/cron/v3"
)

const (
	taskSchedulesMigration = 57
	// An occurrence older than this when the server observes it is recorded as
	// missed instead of started late.
	taskScheduleGraceMS  int64 = 5 * 60_000
	taskScheduleRunsKept       = 500
	taskScheduleBatch          = 64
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

	taskScheduleName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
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
	Enabled       bool     `json:"enabled"`
	NextRunAt     *int64   `json:"next_run_at"`
	LastTaskID    *string  `json:"last_task_id"`
	CreatedAt     int64    `json:"created_at"`
	UpdatedAt     int64    `json:"updated_at"`
}

// TaskScheduleInput carries the operator-supplied definition of a schedule.
type TaskScheduleInput struct {
	Name          string   `json:"name"`
	Cron          string   `json:"cron"`
	Timezone      string   `json:"timezone"`
	Title         string   `json:"title"`
	Specification string   `json:"specification"`
	Labels        []string `json:"labels"`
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

// parseTaskScheduleTiming validates a five-field cron expression (or a
// descriptor such as @hourly) and an IANA timezone.
func parseTaskScheduleTiming(expression, timezone string) (cron.Schedule, *time.Location, error) {
	if expression == "" || strings.Contains(expression, "=") || strings.HasPrefix(expression, "@every") {
		return nil, nil, fmt.Errorf("%w: cron must be a five-field expression or a descriptor such as @hourly", ErrTaskScheduleInput)
	}
	schedule, err := cron.ParseStandard(expression)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: cron: %v", ErrTaskScheduleInput, err)
	}
	if timezone == "" || timezone == "Local" {
		return nil, nil, fmt.Errorf("%w: timezone must be an IANA name such as UTC or America/New_York", ErrTaskScheduleInput)
	}
	location, err := time.LoadLocation(timezone)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: timezone: %v", ErrTaskScheduleInput, err)
	}
	return schedule, location, nil
}

func nextTaskScheduleRun(schedule cron.Schedule, location *time.Location, afterMS int64) (int64, error) {
	next := schedule.Next(time.UnixMilli(afterMS).In(location))
	if next.IsZero() {
		return 0, fmt.Errorf("%w: cron never occurs", ErrTaskScheduleInput)
	}
	return next.UnixMilli(), nil
}

const taskScheduleColumns = `id,project_ident,name,cron,timezone,title,specification,labels,enabled,next_run_at,last_task_id,created_at,updated_at`

func scanTaskSchedule(row scanner) (*TaskSchedule, error) {
	var schedule TaskSchedule
	var labels string
	var next int64
	err := row.Scan(&schedule.ID, &schedule.ProjectIdent, &schedule.Name, &schedule.Cron, &schedule.Timezone, &schedule.Title,
		&schedule.Specification, &labels, &schedule.Enabled, &next, &schedule.LastTaskID, &schedule.CreatedAt, &schedule.UpdatedAt)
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

// NormalizeTaskScheduleInput trims and validates a schedule definition. The
// timezone defaults to UTC.
func NormalizeTaskScheduleInput(input TaskScheduleInput) (TaskScheduleInput, error) {
	input.Name, input.Cron, input.Timezone = strings.TrimSpace(input.Name), strings.TrimSpace(input.Cron), strings.TrimSpace(input.Timezone)
	input.Title, input.Specification = strings.TrimSpace(input.Title), strings.TrimSpace(input.Specification)
	if input.Timezone == "" {
		input.Timezone = "UTC"
	}
	if !taskScheduleName.MatchString(input.Name) {
		return input, fmt.Errorf("%w: name must be 1 to 64 lowercase letters, digits, '-' or '_' and start with a letter or digit", ErrTaskScheduleInput)
	}
	if input.Title == "" || input.Specification == "" {
		return input, fmt.Errorf("%w: title and specification are required", ErrTaskScheduleInput)
	}
	if _, err := taskplatform.RequiredOS(input.Labels); err != nil {
		return input, fmt.Errorf("%w: %v", ErrTaskScheduleInput, err)
	}
	if input.Labels == nil {
		input.Labels = []string{}
	}
	_, _, err := parseTaskScheduleTiming(input.Cron, input.Timezone)
	return input, err
}

// CreateTaskSchedule saves an enabled schedule whose first run is the next
// occurrence after nowMS. An existing name is never replaced, so repeating a
// setup command cannot undo an operator's pause.
func (s *Store) CreateTaskSchedule(ctx context.Context, project string, input TaskScheduleInput, nowMS int64) (*TaskSchedule, error) {
	project = projectid.NormalizeIdent(project)
	input, err := NormalizeTaskScheduleInput(input)
	if err != nil {
		return nil, err
	}
	timing, location, err := parseTaskScheduleTiming(input.Cron, input.Timezone)
	if err != nil {
		return nil, err
	}
	next, err := nextTaskScheduleRun(timing, location, nowMS)
	if err != nil {
		return nil, err
	}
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
	if _, err := tx.ExecContext(ctx, `INSERT INTO task_schedules(id,project_ident,name,cron,timezone,title,specification,labels,enabled,next_run_at,created_at,updated_at)
 VALUES(?,?,?,?,?,?,?,?,1,?,?,?)`, id.String(), project, input.Name, input.Cron, input.Timezone, input.Title, input.Specification, string(labels), next, nowMS, nowMS); err != nil {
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

// SetTaskScheduleEnabled pauses or resumes a schedule. Resuming continues
// from the next occurrence after nowMS; occurrences that passed while paused
// are neither started nor recorded as missed.
func (s *Store) SetTaskScheduleEnabled(ctx context.Context, project, name string, enabled bool, nowMS int64) (*TaskSchedule, error) {
	project = projectid.NormalizeIdent(project)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	read := func() (*TaskSchedule, error) {
		return scanTaskSchedule(tx.QueryRowContext(ctx, "SELECT "+taskScheduleColumns+" FROM task_schedules WHERE project_ident=? AND name=?", project, name))
	}
	schedule, err := read()
	if err != nil {
		return nil, err
	}
	if schedule == nil {
		return nil, ErrTaskScheduleNotFound
	}
	if schedule.Enabled == enabled {
		return schedule, nil
	}
	if enabled {
		timing, location, err := parseTaskScheduleTiming(schedule.Cron, schedule.Timezone)
		if err != nil {
			return nil, err
		}
		next, err := nextTaskScheduleRun(timing, location, nowMS)
		if err != nil {
			return nil, err
		}
		_, err = tx.ExecContext(ctx, "UPDATE task_schedules SET enabled=1,next_run_at=?,updated_at=? WHERE id=?", next, nowMS, schedule.ID)
		if err != nil {
			return nil, err
		}
	} else if _, err := tx.ExecContext(ctx, "UPDATE task_schedules SET enabled=0,updated_at=? WHERE id=?", nowMS, schedule.ID); err != nil {
		return nil, err
	}
	if schedule, err = read(); err != nil {
		return nil, err
	}
	return schedule, tx.Commit()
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
	if limit < 1 || limit > taskScheduleRunsKept {
		return nil, fmt.Errorf("%w: limit must be between 1 and %d", ErrTaskScheduleInput, taskScheduleRunsKept)
	}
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

// ReconcileTaskSchedules settles every enabled schedule that is due at nowMS
// and returns what it recorded. Each due schedule settles at most one
// occurrence and then waits for its next occurrence after nowMS, so downtime
// never produces a backlog.
func (s *Store) ReconcileTaskSchedules(ctx context.Context, nowMS int64) ([]TaskScheduleRun, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT id FROM task_schedules WHERE enabled=1 AND next_run_at<=? ORDER BY next_run_at,id LIMIT ?", nowMS, taskScheduleBatch)
	if err != nil {
		return nil, err
	}
	var due []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		due = append(due, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	var runs []TaskScheduleRun
	var settleErrors []error
	for _, id := range due {
		var run *TaskScheduleRun
		// The task mutation keeps the run record, the schedule advance, and the
		// new task atomic, and wakes ordinary assignment after commit.
		err := s.taskMutation(ctx, nil, func(tx *sql.Tx, _ *agent.Origin) error {
			schedule, err := scanTaskSchedule(tx.QueryRowContext(ctx, "SELECT "+taskScheduleColumns+" FROM task_schedules WHERE id=?", id))
			if err != nil {
				return err
			}
			if schedule == nil || schedule.NextRunAt == nil || *schedule.NextRunAt > nowMS {
				return nil // Paused, removed, or already settled since the due read.
			}
			run, err = settleTaskSchedule(ctx, tx, schedule, nowMS)
			return err
		})
		if err != nil {
			settleErrors = append(settleErrors, fmt.Errorf("settle task schedule %s: %w", id, err))
			continue
		}
		if run != nil {
			runs = append(runs, *run)
		}
	}
	return runs, errors.Join(settleErrors...)
}

func settleTaskSchedule(ctx context.Context, tx *sql.Tx, schedule *TaskSchedule, nowMS int64) (*TaskScheduleRun, error) {
	timing, location, err := parseTaskScheduleTiming(schedule.Cron, schedule.Timezone)
	if err != nil {
		return nil, err
	}
	next, err := nextTaskScheduleRun(timing, location, nowMS)
	if err != nil {
		return nil, err
	}
	due := *schedule.NextRunAt
	stamp := func(ms int64) string { return time.UnixMilli(ms).In(location).Format(time.RFC3339) }
	run := &TaskScheduleRun{ScheduleID: schedule.ID, ProjectIdent: schedule.ProjectIdent, Name: schedule.Name, ScheduledFor: due, RecordedAt: nowMS}
	settle := func(outcome, detail string) {
		run.Outcome = outcome
		if detail != "" {
			run.Detail = &detail
		}
	}
	project, err := getProject(ctx, tx, schedule.ProjectIdent)
	if err != nil {
		return nil, err
	}
	var openID, openStatus string
	if schedule.LastTaskID != nil {
		err := tx.QueryRowContext(ctx, "SELECT id,status FROM tasks WHERE id=? AND status IN ('todo','in_progress','stalled')", *schedule.LastTaskID).Scan(&openID, &openStatus)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}
	switch {
	case nowMS-due > taskScheduleGraceMS:
		settle(TaskScheduleMissed, fmt.Sprintf("Occurrences from %s until %s were not started because the server was not reconciling schedules. Missed occurrences are not replayed.", stamp(due), stamp(nowMS)))
	case project == nil || project.ArchivedAt != nil:
		settle(TaskScheduleFailed, "The project is archived.")
	case openID != "":
		settle(TaskScheduleSkippedOverlap, fmt.Sprintf("Task %s from the previous run is still %s.", openID, openStatus))
	default:
		details := fmt.Sprintf("%s\n\nschedule: %s\nscheduled_for: %s", schedule.Specification, schedule.Name, stamp(due))
		task, err := insertTaskRecord(ctx, tx, TaskInsert{
			Project: schedule.ProjectIdent, Title: schedule.Title, Reporter: "schedule:" + schedule.Name,
			Details: &details, Labels: schedule.Labels,
		}, nil, "general")
		if err != nil {
			settle(TaskScheduleFailed, "The task could not be created: "+err.Error())
			break
		}
		settle(TaskScheduleStarted, "")
		run.TaskID, run.TaskStatus = &task.ID, &task.Status
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO task_schedule_runs(schedule_id,scheduled_for,recorded_at,outcome,task_id,detail) VALUES(?,?,?,?,?,?)",
		schedule.ID, due, nowMS, run.Outcome, run.TaskID, run.Detail); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM task_schedule_runs WHERE schedule_id=? AND id<=
 (SELECT id FROM task_schedule_runs WHERE schedule_id=? ORDER BY id DESC LIMIT 1 OFFSET ?)`, schedule.ID, schedule.ID, taskScheduleRunsKept); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE task_schedules SET next_run_at=?,last_task_id=COALESCE(?,last_task_id) WHERE id=?", next, run.TaskID, schedule.ID); err != nil {
		return nil, err
	}
	return run, nil
}
