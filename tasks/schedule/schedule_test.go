package schedule

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/identity/agent"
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

func TestTaskScheduleUpdateChangesOnlySuppliedFields(t *testing.T) {
	at := func(hour, minute int) int64 { return time.Date(2026, 12, 10, hour, minute, 0, 0, time.UTC).UnixMilli() }
	text := func(value string) *string { return &value }
	off := false
	saved := hourlySchedule()
	tests := []struct {
		name    string
		target  string
		paused  bool
		update  storage.TaskScheduleUpdate
		want    storage.TaskScheduleInput
		next    int64
		wantErr error
	}{
		{name: "specification only keeps the timing", update: storage.TaskScheduleUpdate{Specification: text(" Run two cycles. ")},
			want: storage.TaskScheduleInput{Cron: saved.Cron, Timezone: "UTC", Title: saved.Title, Specification: "Run two cycles.", Labels: saved.Labels}, next: at(10, 0)},
		{name: "cron moves an enabled schedule to its next occurrence", update: storage.TaskScheduleUpdate{Cron: text("15 * * * *")},
			want: storage.TaskScheduleInput{Cron: "15 * * * *", Timezone: "UTC", Title: saved.Title, Specification: saved.Specification, Labels: saved.Labels}, next: at(10, 15)},
		{name: "timezone moves an enabled schedule to its next occurrence", update: storage.TaskScheduleUpdate{Cron: text("0 6 * * *"), Timezone: text("America/New_York")},
			want: storage.TaskScheduleInput{Cron: "0 6 * * *", Timezone: "America/New_York", Title: saved.Title, Specification: saved.Specification, Labels: saved.Labels}, next: at(11, 0)},
		{name: "cron on a paused schedule leaves it paused", paused: true, update: storage.TaskScheduleUpdate{Cron: text("15 * * * *")},
			want: storage.TaskScheduleInput{Cron: "15 * * * *", Timezone: "UTC", Title: saved.Title, Specification: saved.Specification, Labels: saved.Labels}},
		{name: "every definition field", update: storage.TaskScheduleUpdate{Title: text("Daily"), Labels: &[]string{"os:windows", "sre"}, Hostname: text(" Defcon2 ")},
			want: storage.TaskScheduleInput{Cron: saved.Cron, Timezone: "UTC", Title: "Daily", Specification: saved.Specification, Labels: []string{"os:windows", "sre"}, Hostname: "Defcon2"}, next: at(10, 0)},
		{name: "empty labels clear the set", update: storage.TaskScheduleUpdate{Labels: &[]string{}},
			want: storage.TaskScheduleInput{Cron: saved.Cron, Timezone: "UTC", Title: saved.Title, Specification: saved.Specification, Labels: []string{}}, next: at(10, 0)},
		{name: "pausing together with an edit", update: storage.TaskScheduleUpdate{Title: text("Daily"), Enabled: &off},
			want: storage.TaskScheduleInput{Cron: saved.Cron, Timezone: "UTC", Title: "Daily", Specification: saved.Specification, Labels: saved.Labels}},
		{name: "invalid cron", update: storage.TaskScheduleUpdate{Cron: text("every hour")}, wantErr: storage.ErrTaskScheduleInput},
		{name: "invalid timezone", update: storage.TaskScheduleUpdate{Timezone: text("Mars/Olympus")}, wantErr: storage.ErrTaskScheduleInput},
		{name: "cron that never occurs", update: storage.TaskScheduleUpdate{Cron: text("0 0 31 2 *")}, wantErr: storage.ErrTaskScheduleInput},
		{name: "cron that never occurs on a paused schedule", paused: true, update: storage.TaskScheduleUpdate{Cron: text("0 0 31 2 *")}, wantErr: storage.ErrTaskScheduleInput},
		{name: "empty label", update: storage.TaskScheduleUpdate{Labels: &[]string{"os:linux", " "}}, wantErr: storage.ErrTaskScheduleInput},
		{name: "invalid label", update: storage.TaskScheduleUpdate{Labels: &[]string{"os:plan9"}}, wantErr: storage.ErrTaskScheduleInput},
		{name: "empty title", update: storage.TaskScheduleUpdate{Title: text(" ")}, wantErr: storage.ErrTaskScheduleInput},
		{name: "empty specification", update: storage.TaskScheduleUpdate{Specification: text("")}, wantErr: storage.ErrTaskScheduleInput},
		{name: "hostname with a space", update: storage.TaskScheduleUpdate{Hostname: text("two machines")}, wantErr: storage.ErrTaskScheduleInput},
		{name: "unknown schedule", target: "absent", update: storage.TaskScheduleUpdate{Title: text("Daily")}, wantErr: storage.ErrTaskScheduleNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, _, ctx := scheduleFixture(t)
			if _, err := Create(ctx, s, "sre", saved, at(9, 30)); err != nil {
				t.Fatal(err)
			}
			if tt.paused {
				if _, err := SetEnabled(ctx, s, "sre", saved.Name, false, at(9, 35)); err != nil {
					t.Fatal(err)
				}
			}
			before, err := s.TaskSchedules(ctx, "sre")
			if err != nil {
				t.Fatal(err)
			}
			target := saved.Name
			if tt.target != "" {
				target = tt.target
			}
			got, err := Update(ctx, s, "sre", target, tt.update, at(9, 40))
			after, listErr := s.TaskSchedules(ctx, "sre")
			if listErr != nil {
				t.Fatal(listErr)
			}
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) || !reflect.DeepEqual(after, before) {
					t.Errorf("Update(%s)\n Recv: %v, saved %+v\n Want %v, saved %+v", tt.name, err, after, tt.wantErr, before)
				}
				return
			}
			if err != nil {
				t.Fatalf("Update(%s): %v", tt.name, err)
			}
			tt.want.Name = saved.Name
			recv := storage.TaskScheduleInput{Name: got.Name, Cron: got.Cron, Timezone: got.Timezone, Title: got.Title, Specification: got.Specification, Labels: got.Labels, Hostname: got.Hostname}
			var next int64
			if got.NextRunAt != nil {
				next = *got.NextRunAt
			}
			if !reflect.DeepEqual(recv, tt.want) || next != tt.next || got.Enabled != (tt.next != 0) || !reflect.DeepEqual(after, []storage.TaskSchedule{*got}) {
				t.Errorf("Update(%s)\n Recv: %+v next=%d enabled=%v\n Want %+v next=%d", tt.name, recv, next, got.Enabled, tt.want, tt.next)
			}
			if tt.paused {
				resumed, err := SetEnabled(ctx, s, "sre", saved.Name, true, at(9, 50))
				if err != nil || resumed.NextRunAt == nil || *resumed.NextRunAt != at(10, 15) {
					t.Errorf("resume after a cron change\n Recv: %+v, %v\n Want next %d", resumed, err, at(10, 15))
				}
			}
		})
	}
}

// An edit reaches the next started task and leaves the task already started,
// the recorded runs and the timing as they were.
func TestTaskScheduleUpdateAppliesFromTheNextStartedTask(t *testing.T) {
	s, db, ctx := scheduleFixture(t)
	at := func(hour, minute int) int64 { return time.Date(2026, 12, 10, hour, minute, 0, 0, time.UTC).UnixMilli() }
	details := func(id string) string {
		var text string
		if err := db.QueryRow("SELECT details FROM tasks WHERE id=?", id).Scan(&text); err != nil {
			t.Fatal(err)
		}
		return text
	}
	if _, err := Create(ctx, s, "sre", hourlySchedule(), at(9, 30)); err != nil {
		t.Fatal(err)
	}
	first, err := Reconcile(ctx, s, at(10, 0))
	if err != nil || len(first) != 1 || first[0].TaskID == nil {
		t.Fatalf("first occurrence: %+v %v", first, err)
	}
	if _, err := db.Exec("UPDATE tasks SET status='done' WHERE id=?", *first[0].TaskID); err != nil {
		t.Fatal(err)
	}
	specification := "Run two cycles."
	updated, err := Update(ctx, s, "sre", "hourly-loop", storage.TaskScheduleUpdate{Specification: &specification}, at(10, 20))
	if err != nil || updated.Cron != "0 * * * *" || updated.NextRunAt == nil || *updated.NextRunAt != at(11, 0) ||
		updated.LastTaskID == nil || *updated.LastTaskID != *first[0].TaskID {
		t.Fatalf("update: %+v %v", updated, err)
	}
	if history, err := Runs(ctx, s, "sre", "hourly-loop", 10); err != nil || len(history) != 1 || *history[0].TaskID != *first[0].TaskID {
		t.Fatalf("run history after the update: %+v %v", history, err)
	}
	if got := details(*first[0].TaskID); !strings.HasPrefix(got, "Run one bounded cycle.") {
		t.Fatalf("started task changed: %q", got)
	}
	second, err := Reconcile(ctx, s, at(11, 0))
	if err != nil || len(second) != 1 || second[0].TaskID == nil {
		t.Fatalf("second occurrence: %+v %v", second, err)
	}
	if got := details(*second[0].TaskID); !strings.HasPrefix(got, "Run two cycles.") {
		t.Fatalf("next started task: %q", got)
	}
}

// A schedule that names a machine starts tasks only that machine's agents
// take. While the machine is away the task waits for it.
func TestTaskScheduleHostnameKeepsStartedTasksOnOneMachine(t *testing.T) {
	type occurrence struct {
		online []string
		// want maps a schedule to the machine that owns its task; "" is queued.
		want map[string]string
	}
	tests := []struct {
		name      string
		schedules map[string]string
		passes    []occurrence
		// retarget names the machine schedule "one" is updated to after the first pass.
		retarget string
		reason   string
	}{
		{name: "named machine among two takes every occurrence", schedules: map[string]string{"one": "BETA"},
			passes: []occurrence{{online: []string{"alpha", "beta"}, want: map[string]string{"one": "beta"}}, {online: []string{"alpha", "beta"}, want: map[string]string{"one": "beta"}},
				{online: []string{"alpha", "beta"}, want: map[string]string{"one": "beta"}}}},
		{name: "task waits for a disconnected machine", schedules: map[string]string{"one": "beta"}, reason: "Waiting for machine beta to run agents for this project",
			passes: []occurrence{{online: []string{"alpha"}, want: map[string]string{"one": ""}}}},
		{name: "two schedules run on their own machines", schedules: map[string]string{"one": "alpha", "two": "beta"},
			passes: []occurrence{{online: []string{"alpha", "beta"}, want: map[string]string{"one": "alpha", "two": "beta"}}, {online: []string{"beta", "alpha"}, want: map[string]string{"one": "alpha", "two": "beta"}}}},
		{name: "existing schedule updated to one machine keeps its history", schedules: map[string]string{"one": ""}, retarget: "Defcon1",
			passes: []occurrence{{online: []string{"alpha"}, want: map[string]string{"one": "alpha"}}, {online: []string{"alpha", "defcon1"}, want: map[string]string{"one": "defcon1"}},
				{online: []string{"alpha", "defcon1"}, want: map[string]string{"one": "defcon1"}}}},
		{name: "schedule without a machine goes to any", schedules: map[string]string{"one": ""},
			passes: []occurrence{{online: []string{"alpha"}, want: map[string]string{"one": "alpha"}}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, db, ctx := scheduleFixture(t)
			start := time.Date(2026, 12, 10, 9, 30, 0, 0, time.UTC)
			for name, hostname := range tt.schedules {
				input := hourlySchedule()
				input.Name, input.Hostname = name, hostname
				if _, err := Create(ctx, s, "sre", input, start.UnixMilli()); err != nil {
					t.Fatal(err)
				}
			}
			sequence := int64(0)
			machineOf := map[string]string{"": ""}
			// connect reports one idle task agent session per online machine.
			connect := func(now time.Time, online []string) {
				for _, host := range online {
					sequence++
					activity := now.Add(-10 * time.Minute).UnixMilli()
					session := uuid.NewString()
					machineOf[session] = host
					agent := storage.PresenceAgent{ProjectIdent: "sre", Hostname: &host, AutoAssign: true, LastActivityAt: &activity,
						Origin: agent.Origin{SessionID: session, InstanceID: session, Provider: "codex", OS: "linux"}}
					if ok, err := s.ReportPresence(ctx, storage.PresenceReport{Source: host, Sequence: sequence, Agents: []storage.PresenceAgent{agent}}, now); err != nil || !ok {
						t.Fatalf("report presence for %s: %v %v", host, ok, err)
					}
				}
				if err := s.ReconcileAssignments(ctx, now); err != nil {
					t.Fatal(err)
				}
			}
			owners := func() map[string]string {
				rows, err := db.Query("SELECT reporter,COALESCE(json_extract(owner_origin_json,'$.session_id'),'') FROM tasks WHERE status<>'done'")
				if err != nil {
					t.Fatal(err)
				}
				defer rows.Close()
				got := map[string]string{}
				for rows.Next() {
					var reporter, session string
					if err := rows.Scan(&reporter, &session); err != nil {
						t.Fatal(err)
					}
					got[strings.TrimPrefix(reporter, "schedule:")] = machineOf[session]
				}
				return got
			}
			var now time.Time
			for pass, occurrence := range tt.passes {
				now = start.Add(time.Duration(pass)*time.Hour + 30*time.Minute)
				if _, err := db.Exec("UPDATE tasks SET status='done'"); err != nil {
					t.Fatal(err)
				}
				runs, err := Reconcile(ctx, s, now.UnixMilli())
				if err != nil || len(runs) != len(tt.schedules) {
					t.Fatalf("pass %d: %+v %v", pass, runs, err)
				}
				for _, run := range runs {
					if run.Outcome != storage.TaskScheduleStarted {
						t.Fatalf("pass %d outcome: %+v", pass, run)
					}
				}
				connect(now, occurrence.online)
				if got := owners(); !reflect.DeepEqual(got, occurrence.want) {
					t.Errorf("pass %d task machines\n Recv: %#v\n Want %#v", pass, got, occurrence.want)
				}
				if pass == 0 && tt.retarget != "" {
					if _, err := Update(ctx, s, "sre", "one", storage.TaskScheduleUpdate{Hostname: &tt.retarget}, now.UnixMilli()); err != nil {
						t.Fatal(err)
					}
				}
			}
			if history, err := Runs(ctx, s, "sre", "one", 10); err != nil || len(history) != len(tt.passes) {
				t.Errorf("run history\n Recv: %d runs, %v\n Want %d", len(history), err, len(tt.passes))
			}
			if tt.reason == "" {
				return
			}
			queued, err := s.Tasks(ctx, "sre", []string{"todo"}, false)
			if err != nil || len(queued) != 1 || queued[0].QueueReason != tt.reason {
				t.Fatalf("queued task\n Recv: %+v, %v\n Want reason %#v", queued, err, tt.reason)
			}
			connect(now.Add(time.Minute), []string{"alpha", "beta"})
			if got, want := owners(), (map[string]string{"one": "beta"}); !reflect.DeepEqual(got, want) {
				t.Errorf("after the machine connects\n Recv: %#v\n Want %#v", got, want)
			}
		})
	}
}

// A schedule saved before empty labels were refused can still be paused,
// resumed and edited one field at a time.
func TestTaskScheduleUpdateKeepsLabelsSavedBeforeValidation(t *testing.T) {
	text := func(value string) *string { return &value }
	off, on := false, true
	legacy := []string{"", " os:linux"}
	tests := []struct {
		name    string
		update  storage.TaskScheduleUpdate
		want    []string
		wantErr error
	}{
		{name: "pause", update: storage.TaskScheduleUpdate{Enabled: &off}, want: legacy},
		{name: "resume", update: storage.TaskScheduleUpdate{Enabled: &on, Title: text("Daily")}, want: legacy},
		{name: "specification only", update: storage.TaskScheduleUpdate{Specification: text("Run two cycles.")}, want: legacy},
		{name: "new labels replace them", update: storage.TaskScheduleUpdate{Labels: &[]string{"os:linux"}}, want: []string{"os:linux"}},
		{name: "new labels with an empty element", update: storage.TaskScheduleUpdate{Labels: &[]string{"os:linux", ""}}, want: legacy, wantErr: storage.ErrTaskScheduleInput},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, db, ctx := scheduleFixture(t)
			now := time.Date(2026, 12, 10, 9, 30, 0, 0, time.UTC).UnixMilli()
			if _, err := Create(ctx, s, "sre", hourlySchedule(), now); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(`UPDATE task_schedules SET labels='["", " os:linux"]'`); err != nil {
				t.Fatal(err)
			}
			_, err := Update(ctx, s, "sre", "hourly-loop", tt.update, now)
			saved, listErr := s.TaskSchedules(ctx, "sre")
			if listErr != nil || len(saved) != 1 {
				t.Fatalf("list: %+v %v", saved, listErr)
			}
			if !errors.Is(err, tt.wantErr) || !reflect.DeepEqual(saved[0].Labels, tt.want) {
				t.Errorf("Update(%s)\n Recv: %v, labels %#v\n Want %v, labels %#v", tt.name, err, saved[0].Labels, tt.wantErr, tt.want)
			}
		})
	}
}
