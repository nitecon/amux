// Package schedule manages the timing and validation of recurring tasks.
package schedule

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	_ "time/tzdata" // Schedules name IANA zones on hosts without a zone database.
	"unicode"

	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/tasks/platform"
	"github.com/robfig/cron/v3"
)

const (
	settlementBatch = 64
	historyLimit    = 500
)

var scheduleName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// parseTaskScheduleTiming validates a five-field cron expression (or a
// descriptor such as @hourly) and an IANA timezone.
func parseTaskScheduleTiming(expression, timezone string) (cron.Schedule, *time.Location, error) {
	if expression == "" || strings.Contains(expression, "=") || strings.HasPrefix(expression, "@every") {
		return nil, nil, fmt.Errorf("%w: cron must be a five-field expression or a descriptor such as @hourly", storage.ErrTaskScheduleInput)
	}
	schedule, err := cron.ParseStandard(expression)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: cron: %v", storage.ErrTaskScheduleInput, err)
	}
	if timezone == "" || timezone == "Local" {
		return nil, nil, fmt.Errorf("%w: timezone must be an IANA name such as UTC or America/New_York", storage.ErrTaskScheduleInput)
	}
	location, err := time.LoadLocation(timezone)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: timezone: %v", storage.ErrTaskScheduleInput, err)
	}
	return schedule, location, nil
}

func nextOccurrence(expression, timezone string, afterMS int64) (time.Time, error) {
	schedule, location, err := parseTaskScheduleTiming(expression, timezone)
	if err != nil {
		return time.Time{}, err
	}
	next := schedule.Next(time.UnixMilli(afterMS).In(location))
	if next.IsZero() {
		return time.Time{}, fmt.Errorf("%w: cron never occurs", storage.ErrTaskScheduleInput)
	}
	return next, nil
}

// NormalizeInput trims and validates a schedule definition. The
// timezone defaults to UTC.
func NormalizeInput(input storage.TaskScheduleInput) (storage.TaskScheduleInput, error) {
	if err := requireLabels(input.Labels); err != nil {
		return input, err
	}
	input, err := normalizeFields(input)
	if err != nil {
		return input, err
	}
	_, _, err = parseTaskScheduleTiming(input.Cron, input.Timezone)
	return input, err
}

// requireLabels rejects empty labels in a newly supplied set. Labels saved
// before this check are kept when an update leaves them out.
func requireLabels(labels []string) error {
	for _, label := range labels {
		if strings.TrimSpace(label) == "" {
			return fmt.Errorf("%w: labels must be non-empty strings", storage.ErrTaskScheduleInput)
		}
	}
	return nil
}

func normalizeFields(input storage.TaskScheduleInput) (storage.TaskScheduleInput, error) {
	input.Name, input.Cron, input.Timezone = strings.TrimSpace(input.Name), strings.TrimSpace(input.Cron), strings.TrimSpace(input.Timezone)
	input.Title, input.Specification = strings.TrimSpace(input.Title), strings.TrimSpace(input.Specification)
	input.Hostname = strings.TrimSpace(input.Hostname)
	if input.Timezone == "" {
		input.Timezone = "UTC"
	}
	if !scheduleName.MatchString(input.Name) {
		return input, fmt.Errorf("%w: name must be 1 to 64 lowercase letters, digits, '-' or '_' and start with a letter or digit", storage.ErrTaskScheduleInput)
	}
	if input.Title == "" || input.Specification == "" {
		return input, fmt.Errorf("%w: title and specification are required", storage.ErrTaskScheduleInput)
	}
	if len(input.Hostname) > 253 || strings.ContainsFunc(input.Hostname, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return input, fmt.Errorf("%w: hostname must be a machine hostname without spaces, or empty for any machine", storage.ErrTaskScheduleInput)
	}
	if _, err := platform.RequiredOS(input.Labels); err != nil {
		return input, fmt.Errorf("%w: %v", storage.ErrTaskScheduleInput, err)
	}
	if input.Labels == nil {
		input.Labels = []string{}
	}
	return input, nil
}

// Create validates a definition and persists its first occurrence.
func Create(ctx context.Context, store *storage.Store, project string, input storage.TaskScheduleInput, nowMS int64) (*storage.TaskSchedule, error) {
	if err := requireLabels(input.Labels); err != nil {
		return nil, err
	}
	normalized, err := normalizeFields(input)
	if err != nil {
		return nil, err
	}
	next, err := nextOccurrence(normalized.Cron, normalized.Timezone, nowMS)
	if err != nil {
		return nil, err
	}
	return store.CreateTaskSchedule(ctx, project, normalized, nowMS, next.UnixMilli())
}

// SetEnabled pauses or resumes a schedule.
func SetEnabled(ctx context.Context, store *storage.Store, project, name string, enabled bool, nowMS int64) (*storage.TaskSchedule, error) {
	return Update(ctx, store, project, name, storage.TaskScheduleUpdate{Enabled: &enabled}, nowMS)
}

// Update changes the supplied fields of a schedule under the validation of
// Create. A new cron or timezone, or a resume, moves an enabled schedule to its
// next occurrence after nowMS; a paused schedule stays paused. Started tasks
// and recorded runs are not touched.
func Update(ctx context.Context, store *storage.Store, project, name string, update storage.TaskScheduleUpdate, nowMS int64) (*storage.TaskSchedule, error) {
	tx, err := store.BeginTaskScheduleTx(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	schedule, err := tx.ScheduleByName(ctx, project, name)
	if err != nil {
		return nil, err
	}
	if schedule == nil {
		return nil, storage.ErrTaskScheduleNotFound
	}
	current := storage.TaskScheduleInput{
		Name: schedule.Name, Cron: schedule.Cron, Timezone: schedule.Timezone, Title: schedule.Title,
		Specification: schedule.Specification, Labels: schedule.Labels, Hostname: schedule.Hostname,
	}
	input, enabled := current, schedule.Enabled
	for _, field := range []struct {
		value  *string
		target *string
	}{{update.Cron, &input.Cron}, {update.Timezone, &input.Timezone}, {update.Title, &input.Title},
		{update.Specification, &input.Specification}, {update.Hostname, &input.Hostname}} {
		if field.value != nil {
			*field.target = *field.value
		}
	}
	if update.Labels != nil {
		if err := requireLabels(*update.Labels); err != nil {
			return nil, err
		}
		input.Labels = *update.Labels
	}
	if update.Enabled != nil {
		enabled = *update.Enabled
	}
	if input, err = normalizeFields(input); err != nil {
		return nil, err
	}
	// A paused schedule must also be able to resume on its timing.
	next, err := nextOccurrence(input.Cron, input.Timezone, nowMS)
	if err != nil {
		return nil, err
	}
	retimed := input.Cron != current.Cron || input.Timezone != current.Timezone
	if !retimed && enabled == schedule.Enabled && input.Title == current.Title && input.Specification == current.Specification &&
		input.Hostname == current.Hostname && slices.Equal(input.Labels, current.Labels) {
		return schedule, nil
	}
	var nextMS *int64
	if enabled && (retimed || !schedule.Enabled) {
		value := next.UnixMilli()
		nextMS = &value
	}
	if err := tx.Update(ctx, schedule.ID, input, enabled, nowMS, nextMS); err != nil {
		return nil, err
	}
	schedule, err = tx.Schedule(ctx, schedule.ID)
	if err != nil {
		return nil, err
	}
	return schedule, tx.Commit()
}

// Runs lists recent occurrences up to the retained history size.
func Runs(ctx context.Context, store *storage.Store, project, name string, limit int) ([]storage.TaskScheduleRun, error) {
	if limit < 1 || limit > historyLimit {
		return nil, fmt.Errorf("%w: limit must be between 1 and %d", storage.ErrTaskScheduleInput, historyLimit)
	}
	return store.TaskScheduleRuns(ctx, project, name, limit)
}

// Reconcile settles due occurrences without replaying a downtime backlog.
func Reconcile(ctx context.Context, store *storage.Store, nowMS int64) ([]storage.TaskScheduleRun, error) {
	ids, err := store.DueTaskScheduleIDs(ctx, nowMS, settlementBatch)
	if err != nil {
		return nil, err
	}
	var runs []storage.TaskScheduleRun
	var settleErrors []error
	for _, id := range ids {
		run, err := settleOccurrence(ctx, store, id, nowMS)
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

func settleOccurrence(ctx context.Context, store *storage.Store, id string, nowMS int64) (*storage.TaskScheduleRun, error) {
	tx, err := store.BeginTaskScheduleTx(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	schedule, err := tx.Schedule(ctx, id)
	if err != nil || schedule == nil || !schedule.Enabled || schedule.NextRunAt == nil || *schedule.NextRunAt > nowMS {
		return nil, err
	}
	next, err := nextOccurrence(schedule.Cron, schedule.Timezone, nowMS)
	if err != nil {
		return nil, err
	}
	project, err := tx.Project(ctx, schedule.ProjectIdent)
	if err != nil {
		return nil, err
	}
	var previousStatus string
	if schedule.LastTaskID != nil {
		previousStatus, err = tx.TaskStatus(ctx, *schedule.LastTaskID)
		if err != nil {
			return nil, err
		}
	}
	run := &storage.TaskScheduleRun{ScheduleID: id, ProjectIdent: schedule.ProjectIdent, Name: schedule.Name, ScheduledFor: *schedule.NextRunAt, RecordedAt: nowMS}
	const grace = 5 * time.Minute
	stamp := func(ms int64) string { return time.UnixMilli(ms).In(next.Location()).Format(time.RFC3339) }
	settle := func(outcome, detail string) {
		run.Outcome = outcome
		if detail != "" {
			run.Detail = &detail
		}
	}
	switch {
	case run.RecordedAt-run.ScheduledFor > grace.Milliseconds():
		settle(storage.TaskScheduleMissed, fmt.Sprintf("Occurrences from %s until %s were not started because the server was not reconciling schedules. Missed occurrences are not replayed.", stamp(run.ScheduledFor), stamp(run.RecordedAt)))
	case project == nil || project.ArchivedAt != nil:
		settle(storage.TaskScheduleFailed, "The project is archived.")
	case previousStatus == "todo" || previousStatus == "in_progress" || previousStatus == "stalled":
		settle(storage.TaskScheduleSkippedOverlap, fmt.Sprintf("Task %s from the previous run is still %s.", *schedule.LastTaskID, previousStatus))
	default:
		details := fmt.Sprintf("%s\n\nschedule: %s\nscheduled_for: %s", schedule.Specification, schedule.Name, stamp(run.ScheduledFor))
		if strings.TrimSpace(schedule.Title) == "" {
			settle(storage.TaskScheduleFailed, "The task could not be created: title must be non-empty")
			break
		}
		if _, err := platform.RequiredOS(schedule.Labels); err != nil {
			settle(storage.TaskScheduleFailed, "The task could not be created: "+err.Error())
			break
		}
		task, insertErr, txErr := tx.InsertTask(ctx, storage.TaskInsert{
			Project: schedule.ProjectIdent, Title: schedule.Title, Reporter: "schedule:" + schedule.Name,
			Details: &details, Labels: schedule.Labels,
		}, storage.TaskRouting{Mode: "auto", Hostname: schedule.Hostname})
		if txErr != nil {
			return nil, txErr
		}
		if insertErr != nil {
			settle(storage.TaskScheduleFailed, "The task could not be created: "+insertErr.Error())
			break
		}
		settle(storage.TaskScheduleStarted, "")
		run.TaskID, run.TaskStatus = &task.ID, &task.Status
	}
	if err := tx.InsertRun(ctx, *run); err != nil {
		return nil, err
	}
	if err := tx.PruneRuns(ctx, id, historyLimit); err != nil {
		return nil, err
	}
	if err := tx.Advance(ctx, id, next.UnixMilli(), run.TaskID); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	if run.TaskID != nil {
		store.NotifyTaskEventChanges()
	}
	return run, nil
}
