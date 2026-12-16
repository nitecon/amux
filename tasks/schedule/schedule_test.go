package schedule

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nitecon/amux/storage"
)

func scheduleFixture(t *testing.T) (*storage.Store, *sql.DB, context.Context) {
	t.Helper()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "schedule.sqlite")
	s, err := storage.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := s.InsertProject(ctx, storage.Project{Ident: "sre", ChannelName: "sre", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	return s, db, ctx
}

func hourlySchedule() storage.TaskScheduleInput {
	return storage.TaskScheduleInput{Name: "hourly-loop", Cron: "0 * * * *", Timezone: "UTC", Title: "SRE hourly loop", Specification: "Run one bounded cycle.", Labels: []string{"os:linux"}}
}

func scheduleTaskStatuses(t *testing.T, db *sql.DB) map[string]string {
	t.Helper()
	rows, err := db.Query("SELECT id,status FROM tasks WHERE reporter='schedule:hourly-loop'")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	statuses := map[string]string{}
	for rows.Next() {
		var id, status string
		if err := rows.Scan(&id, &status); err != nil {
			t.Fatal(err)
		}
		statuses[id] = status
	}
	return statuses
}

func TestTaskScheduleRejectsInvalidDefinitions(t *testing.T) {
	s, _, ctx := scheduleFixture(t)
	now := time.Date(2026, 12, 10, 9, 30, 0, 0, time.UTC).UnixMilli()
	for name, mutate := range map[string]func(*storage.TaskScheduleInput){
		"six-field cron":    func(i *storage.TaskScheduleInput) { i.Cron = "0 0 * * * *" },
		"fixed interval":    func(i *storage.TaskScheduleInput) { i.Cron = "@every 1s" },
		"embedded timezone": func(i *storage.TaskScheduleInput) { i.Cron = "CRON_TZ=UTC 0 * * * *" },
		"unknown timezone":  func(i *storage.TaskScheduleInput) { i.Timezone = "Mars/Olympus" },
		"server local time": func(i *storage.TaskScheduleInput) { i.Timezone = "Local" },
		"uppercase name":    func(i *storage.TaskScheduleInput) { i.Name = "Hourly Loop" },
		"empty title":       func(i *storage.TaskScheduleInput) { i.Title = " " },
		"no specification":  func(i *storage.TaskScheduleInput) { i.Specification = "" },
		"conflicting OS":    func(i *storage.TaskScheduleInput) { i.Labels = []string{"os:linux", "os:windows"} },
	} {
		input := hourlySchedule()
		mutate(&input)
		if _, err := Create(ctx, s, "sre", input, now); !errors.Is(err, storage.ErrTaskScheduleInput) {
			t.Errorf("%s: got %v, want storage.ErrTaskScheduleInput", name, err)
		}
	}
	if _, err := Create(ctx, s, "absent", hourlySchedule(), now); !errors.Is(err, storage.ErrTaskScheduleNotFound) {
		t.Fatalf("unknown project: %v", err)
	}
	if schedules, err := s.TaskSchedules(ctx, "sre"); err != nil || len(schedules) != 0 {
		t.Fatalf("rejected definitions were saved: %+v %v", schedules, err)
	}
}

func TestTaskScheduleContinuesAfterSettlementError(t *testing.T) {
	s, db, ctx := scheduleFixture(t)
	now := time.Date(2026, 12, 10, 9, 30, 0, 0, time.UTC).UnixMilli()
	input := hourlySchedule()
	input.Name, input.Cron = "broken", "59 * * * *"
	broken, err := Create(ctx, s, "sre", input, now)
	if err != nil {
		t.Fatal(err)
	}
	healthy, err := Create(ctx, s, "sre", hourlySchedule(), now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "UPDATE task_schedules SET cron='invalid' WHERE id=?", broken.ID); err != nil {
		t.Fatal(err)
	}

	runs, err := Reconcile(ctx, s, *healthy.NextRunAt)
	if !errors.Is(err, storage.ErrTaskScheduleInput) || !strings.Contains(err.Error(), broken.ID) {
		t.Fatalf("expected invalid schedule error for %s, got %v", broken.ID, err)
	}
	if len(runs) != 1 || runs[0].ScheduleID != healthy.ID || runs[0].Outcome != storage.TaskScheduleStarted {
		t.Fatalf("expected healthy schedule to start, got %+v", runs)
	}
}

func TestTaskScheduleRollsBackAnUnreadableCreatedTask(t *testing.T) {
	s, db, ctx := scheduleFixture(t)
	now := time.Date(2026, 12, 10, 9, 30, 0, 0, time.UTC).UnixMilli()
	item, err := Create(ctx, s, "sre", hourlySchedule(), now)
	if err != nil {
		t.Fatal(err)
	}
	// A failed final read must roll back the inserted row before the
	// failed schedule occurrence and next timestamp commit.
	_, err = db.ExecContext(ctx, `CREATE TRIGGER fail_scheduled_task_read AFTER INSERT ON tasks
		WHEN NEW.reporter='schedule:hourly-loop'
		BEGIN UPDATE tasks SET routing_json='invalid' WHERE id=NEW.id; END`)
	if err != nil {
		t.Fatal(err)
	}
	runs, err := Reconcile(ctx, s, *item.NextRunAt)
	if err != nil || len(runs) != 1 || runs[0].Outcome != storage.TaskScheduleFailed || runs[0].TaskID != nil {
		t.Fatalf("settlement: %+v %v", runs, err)
	}
	if statuses := scheduleTaskStatuses(t, db); len(statuses) != 0 {
		t.Fatalf("failed occurrence left a task: %v", statuses)
	}
	schedules, err := s.TaskSchedules(ctx, "sre")
	if err != nil || len(schedules) != 1 || schedules[0].NextRunAt == nil || *schedules[0].NextRunAt <= *item.NextRunAt {
		t.Fatalf("failed occurrence did not advance: %+v %v", schedules, err)
	}
}

func TestTaskScheduleUsesTheConfiguredTimezone(t *testing.T) {
	s, _, ctx := scheduleFixture(t)
	input := hourlySchedule()
	input.Cron, input.Timezone = "30 9 * * *", "America/New_York"
	// 2026-12-10 12:00 UTC is 07:00 in New York (UTC-5), so 09:30 local is 14:30 UTC.
	schedule, err := Create(ctx, s, "sre", input, time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC).UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2026, 12, 10, 14, 30, 0, 0, time.UTC).UnixMilli()
	if schedule.NextRunAt == nil || *schedule.NextRunAt != want {
		t.Fatalf("next run %v, want %d", schedule.NextRunAt, want)
	}
}

func TestTaskScheduleStartsADistinctTaskPerOccurrenceWithoutOverlap(t *testing.T) {
	s, db, ctx := scheduleFixture(t)
	at := func(hour, minute, second int) int64 {
		return time.Date(2026, 12, 10, hour, minute, second, 0, time.UTC).UnixMilli()
	}
	schedule, err := Create(ctx, s, "sre", hourlySchedule(), at(9, 30, 0))
	if err != nil || schedule.NextRunAt == nil || *schedule.NextRunAt != at(10, 0, 0) || !schedule.Enabled {
		t.Fatalf("create: %+v %v", schedule, err)
	}
	if _, err := Create(ctx, s, "sre", hourlySchedule(), at(9, 31, 0)); !errors.Is(err, storage.ErrTaskScheduleExists) {
		t.Fatalf("duplicate name: %v", err)
	}
	if runs, err := Reconcile(ctx, s, at(9, 59, 59)); err != nil || len(runs) != 0 {
		t.Fatalf("ran before due: %+v %v", runs, err)
	}

	runs, err := Reconcile(ctx, s, at(10, 0, 1))
	if err != nil || len(runs) != 1 || runs[0].Outcome != storage.TaskScheduleStarted || runs[0].TaskID == nil || runs[0].ScheduledFor != at(10, 0, 0) {
		t.Fatalf("first occurrence: %+v %v", runs, err)
	}
	first := *runs[0].TaskID
	task, err := s.Task(ctx, "sre", first)
	if err != nil {
		t.Fatal(err)
	}
	// The run is ordinary queued work: unowned and auto-routed, so normal
	// assignment gives it to an enrolled worker's own execution.
	if task.Task.Status != "todo" || task.Task.OwnerOrigin != nil || task.Task.OwnerAgentID != nil || string(task.Task.Routing) != `{"mode":"auto"}` ||
		task.Task.Reporter != "schedule:hourly-loop" || task.Task.Title != "SRE hourly loop" || len(task.Task.Labels) != 1 || task.Task.Labels[0] != "os:linux" ||
		task.Task.Details == nil || !strings.HasPrefix(*task.Task.Details, "Run one bounded cycle.") ||
		!strings.Contains(*task.Task.Details, "schedule: hourly-loop\nscheduled_for: 2026-12-10T10:00:00Z") {
		t.Fatalf("scheduled task: %+v details=%v", task.Task, task.Task.Details)
	}
	var created int
	if err := db.QueryRow("SELECT COUNT(*) FROM task_events WHERE kind='task_created' AND json_extract(task_json,'$.id')=?", first).Scan(&created); err != nil || created != 1 {
		t.Fatalf("task_created events=%d err=%v", created, err)
	}
	if runs, err := Reconcile(ctx, s, at(10, 0, 2)); err != nil || len(runs) != 0 {
		t.Fatalf("occurrence settled twice: %+v %v", runs, err)
	}

	// The 10:00 task is still queued at 11:00, so the cycle is skipped.
	runs, err = Reconcile(ctx, s, at(11, 0, 0))
	if err != nil || len(runs) != 1 || runs[0].Outcome != storage.TaskScheduleSkippedOverlap || runs[0].TaskID != nil ||
		runs[0].Detail == nil || !strings.Contains(*runs[0].Detail, first) {
		t.Fatalf("overlapping occurrence: %+v %v", runs, err)
	}
	if _, err := db.Exec("UPDATE tasks SET status='in_progress' WHERE id=?", first); err != nil {
		t.Fatal(err)
	}
	if runs, err = Reconcile(ctx, s, at(12, 0, 0)); err != nil || len(runs) != 1 || runs[0].Outcome != storage.TaskScheduleSkippedOverlap {
		t.Fatalf("occurrence overlapping in-progress work: %+v %v", runs, err)
	}
	if statuses := scheduleTaskStatuses(t, db); len(statuses) != 1 {
		t.Fatalf("skipped occurrences created tasks: %v", statuses)
	}

	// Once the previous run is closed, the next occurrence starts a new task
	// and leaves the completed one closed.
	if _, err := db.Exec("UPDATE tasks SET status='done',done_at=? WHERE id=?", at(12, 30, 0), first); err != nil {
		t.Fatal(err)
	}
	runs, err = Reconcile(ctx, s, at(13, 0, 0))
	if err != nil || len(runs) != 1 || runs[0].Outcome != storage.TaskScheduleStarted || runs[0].TaskID == nil || *runs[0].TaskID == first {
		t.Fatalf("occurrence after completion: %+v %v", runs, err)
	}
	second := *runs[0].TaskID
	if statuses := scheduleTaskStatuses(t, db); len(statuses) != 2 || statuses[first] != "done" || statuses[second] != "todo" {
		t.Fatalf("task history: %v", statuses)
	}

	history, err := Runs(ctx, s, "sre", "hourly-loop", 10)
	if err != nil || len(history) != 4 {
		t.Fatalf("history: %+v %v", history, err)
	}
	if history[0].TaskID == nil || *history[0].TaskID != second || history[0].TaskStatus == nil || *history[0].TaskStatus != "todo" ||
		history[1].Outcome != storage.TaskScheduleSkippedOverlap || history[2].Outcome != storage.TaskScheduleSkippedOverlap ||
		history[3].TaskID == nil || *history[3].TaskID != first || history[3].TaskStatus == nil || *history[3].TaskStatus != "done" {
		t.Fatalf("history order or task status: %+v", history)
	}
	if _, err := Runs(ctx, s, "sre", "absent", 10); !errors.Is(err, storage.ErrTaskScheduleNotFound) {
		t.Fatalf("history of unknown schedule: %v", err)
	}

	// Removing the schedule keeps the tasks it started.
	if err := s.DeleteTaskSchedule(ctx, "sre", "hourly-loop"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteTaskSchedule(ctx, "sre", "hourly-loop"); !errors.Is(err, storage.ErrTaskScheduleNotFound) {
		t.Fatalf("second delete: %v", err)
	}
	var remaining int
	if err := db.QueryRow("SELECT COUNT(*) FROM task_schedule_runs").Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("run records after delete=%d err=%v", remaining, err)
	}
	if statuses := scheduleTaskStatuses(t, db); len(statuses) != 2 {
		t.Fatalf("delete removed tasks: %v", statuses)
	}
}

func TestTaskScheduleRecordsDowntimeAsOneMissedRunWithoutBacklog(t *testing.T) {
	s, db, ctx := scheduleFixture(t)
	at := func(hour, minute int) int64 { return time.Date(2026, 12, 10, hour, minute, 0, 0, time.UTC).UnixMilli() }
	if _, err := Create(ctx, s, "sre", hourlySchedule(), at(9, 30)); err != nil {
		t.Fatal(err)
	}
	// The server first observes the schedule at 13:20: the 10:00 through 13:00
	// occurrences passed while it was down.
	runs, err := Reconcile(ctx, s, at(13, 20))
	if err != nil || len(runs) != 1 || runs[0].Outcome != storage.TaskScheduleMissed || runs[0].TaskID != nil || runs[0].ScheduledFor != at(10, 0) ||
		runs[0].Detail == nil || !strings.Contains(*runs[0].Detail, "2026-12-10T10:00:00Z") || !strings.Contains(*runs[0].Detail, "2026-12-10T13:20:00Z") {
		t.Fatalf("downtime: %+v %v", runs, err)
	}
	if runs, err := Reconcile(ctx, s, at(13, 21)); err != nil || len(runs) != 0 {
		t.Fatalf("missed occurrences were replayed: %+v %v", runs, err)
	}
	if statuses := scheduleTaskStatuses(t, db); len(statuses) != 0 {
		t.Fatalf("missed occurrences created tasks: %v", statuses)
	}
	// A restart shortly after an occurrence still starts it.
	runs, err = Reconcile(ctx, s, at(14, 4))
	if err != nil || len(runs) != 1 || runs[0].Outcome != storage.TaskScheduleStarted || runs[0].ScheduledFor != at(14, 0) {
		t.Fatalf("late occurrence within the grace period: %+v %v", runs, err)
	}
	schedules, err := s.TaskSchedules(ctx, "sre")
	if err != nil || len(schedules) != 1 || schedules[0].NextRunAt == nil || *schedules[0].NextRunAt != at(15, 0) ||
		schedules[0].LastTaskID == nil || *schedules[0].LastTaskID != *runs[0].TaskID {
		t.Fatalf("schedule after late start: %+v %v", schedules, err)
	}
}

func TestTaskSchedulePauseSurvivesDueOccurrencesAndResumesWithoutCatchUp(t *testing.T) {
	s, _, ctx := scheduleFixture(t)
	at := func(hour, minute int) int64 { return time.Date(2026, 12, 10, hour, minute, 0, 0, time.UTC).UnixMilli() }
	if _, err := Create(ctx, s, "sre", hourlySchedule(), at(9, 30)); err != nil {
		t.Fatal(err)
	}
	paused, err := SetEnabled(ctx, s, "sre", "hourly-loop", false, at(9, 45))
	if err != nil || paused.Enabled || paused.NextRunAt != nil {
		t.Fatalf("pause: %+v %v", paused, err)
	}
	if runs, err := Reconcile(ctx, s, at(12, 0)); err != nil || len(runs) != 0 {
		t.Fatalf("paused schedule ran: %+v %v", runs, err)
	}
	// Repeating the setup command must not re-enable a paused schedule.
	if _, err := Create(ctx, s, "sre", hourlySchedule(), at(12, 1)); !errors.Is(err, storage.ErrTaskScheduleExists) {
		t.Fatalf("re-adding a paused schedule: %v", err)
	}
	if schedules, err := s.TaskSchedules(ctx, "sre"); err != nil || len(schedules) != 1 || schedules[0].Enabled {
		t.Fatalf("pause was not preserved: %+v %v", schedules, err)
	}
	resumed, err := SetEnabled(ctx, s, "sre", "hourly-loop", true, at(12, 10))
	if err != nil || !resumed.Enabled || resumed.NextRunAt == nil || *resumed.NextRunAt != at(13, 0) {
		t.Fatalf("resume: %+v %v", resumed, err)
	}
	if runs, err := Reconcile(ctx, s, at(12, 11)); err != nil || len(runs) != 0 {
		t.Fatalf("resume caught up paused occurrences: %+v %v", runs, err)
	}
	runs, err := Reconcile(ctx, s, at(13, 0))
	if err != nil || len(runs) != 1 || runs[0].Outcome != storage.TaskScheduleStarted {
		t.Fatalf("first occurrence after resume: %+v %v", runs, err)
	}
	if history, err := Runs(ctx, s, "sre", "hourly-loop", 10); err != nil || len(history) != 1 {
		t.Fatalf("pause was recorded as runs: %+v %v", history, err)
	}
	if _, err := SetEnabled(ctx, s, "sre", "absent", false, at(13, 1)); !errors.Is(err, storage.ErrTaskScheduleNotFound) {
		t.Fatalf("pause unknown schedule: %v", err)
	}
}

func TestTaskScheduleRecordsFailureForArchivedProjectAndBoundsHistory(t *testing.T) {
	s, db, ctx := scheduleFixture(t)
	start := time.Date(2026, 12, 10, 9, 30, 0, 0, time.UTC)
	input := hourlySchedule()
	input.Cron = "* * * * *"
	if _, err := Create(ctx, s, "sre", input, start.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetProjectArchived(ctx, "sre", true); err != nil {
		t.Fatal(err)
	}
	for minute := 1; minute <= historyLimit+5; minute++ {
		runs, err := Reconcile(ctx, s, start.Add(time.Duration(minute)*time.Minute).UnixMilli())
		if err != nil || len(runs) != 1 || runs[0].Outcome != storage.TaskScheduleFailed || runs[0].Detail == nil {
			t.Fatalf("minute %d: %+v %v", minute, runs, err)
		}
	}
	var kept int
	if err := db.QueryRow("SELECT COUNT(*) FROM task_schedule_runs").Scan(&kept); err != nil || kept != historyLimit {
		t.Fatalf("kept run records=%d err=%v", kept, err)
	}
	if statuses := scheduleTaskStatuses(t, db); len(statuses) != 0 {
		t.Fatalf("archived project received tasks: %v", statuses)
	}
}
