// Package schedule manages the timing and validation of recurring tasks.
package schedule

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"
	_ "time/tzdata" // Schedules name IANA zones on hosts without a zone database.

	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/taskplatform"
	"github.com/robfig/cron/v3"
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
	input, err := normalizeFields(input)
	if err != nil {
		return input, err
	}
	_, _, err = parseTaskScheduleTiming(input.Cron, input.Timezone)
	return input, err
}

func normalizeFields(input storage.TaskScheduleInput) (storage.TaskScheduleInput, error) {
	input.Name, input.Cron, input.Timezone = strings.TrimSpace(input.Name), strings.TrimSpace(input.Cron), strings.TrimSpace(input.Timezone)
	input.Title, input.Specification = strings.TrimSpace(input.Title), strings.TrimSpace(input.Specification)
	if input.Timezone == "" {
		input.Timezone = "UTC"
	}
	if !scheduleName.MatchString(input.Name) {
		return input, fmt.Errorf("%w: name must be 1 to 64 lowercase letters, digits, '-' or '_' and start with a letter or digit", storage.ErrTaskScheduleInput)
	}
	if input.Title == "" || input.Specification == "" {
		return input, fmt.Errorf("%w: title and specification are required", storage.ErrTaskScheduleInput)
	}
	if _, err := taskplatform.RequiredOS(input.Labels); err != nil {
		return input, fmt.Errorf("%w: %v", storage.ErrTaskScheduleInput, err)
	}
	if input.Labels == nil {
		input.Labels = []string{}
	}
	return input, nil
}

// Create validates a definition and persists its first occurrence.
func Create(ctx context.Context, store *storage.Store, project string, input storage.TaskScheduleInput, nowMS int64) (*storage.TaskSchedule, error) {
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

func SetEnabled(ctx context.Context, store *storage.Store, project, name string, enabled bool, nowMS int64) (*storage.TaskSchedule, error) {
	return store.SetTaskScheduleEnabled(ctx, project, name, enabled, nowMS, nextOccurrence)
}

func Reconcile(ctx context.Context, store *storage.Store, nowMS int64) ([]storage.TaskScheduleRun, error) {
	return store.ReconcileTaskSchedules(ctx, nowMS, nextOccurrence)
}
