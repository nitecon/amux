package hud

import (
	"reflect"
	"testing"
	"time"

	"github.com/nitecon/amux/storage"
)

func TestBrowserTasksSortByUpdateSecondAndTitleWithoutReorderingQueue(t *testing.T) {
	b := newLocalBrowser(t)
	b.taskItems = []storage.TaskSummary{
		{ID: "0", Title: "Alpha", UpdatedAt: 1999, Status: "in_progress"},
		{ID: "1", Title: "Zulu", UpdatedAt: 3000, Status: "done"},
		{ID: "2", Title: "beta 2", UpdatedAt: 2999, Status: "todo"},
		{ID: "3", Title: "Alpha 1", UpdatedAt: 2000, Status: "user_review"},
		{ID: "4", Title: "alpha 0", UpdatedAt: 2500, Status: "todo"},
		{ID: "5", Title: "Unknown", Status: "todo"},
	}
	before := append([]storage.TaskSummary(nil), b.taskItems...)
	b.applyTaskFilter()
	if want := []string{"1", "4", "3", "2", "0", "5"}; !reflect.DeepEqual(taskIDs(b.visibleTasks), want) {
		t.Errorf("display order = %v, want %v", taskIDs(b.visibleTasks), want)
	}
	if !reflect.DeepEqual(b.taskItems, before) {
		t.Fatal("display sort changed the underlying queue")
	}
}

func TestTaskBoardKeepsGatewayRankAfterAReorder(t *testing.T) {
	board := newLocalBrowser(t).taskBoard
	board.setItems([]storage.TaskSummary{
		{ID: "later-title", Title: "Zulu", Status: "done", Rank: 0, UpdatedAt: 2000},
		{ID: "earlier-title", Title: "Alpha", Status: "done", Rank: 1, UpdatedAt: 2000},
	})
	if got, want := taskIDs(board.lanes[2].items), []string{"later-title", "earlier-title"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Complete lane order = %v, want gateway rank %v", got, want)
	}
}

func TestScheduledCaptionMarksTasksAScheduleStarted(t *testing.T) {
	at := time.Date(2026, 12, 28, 20, 0, 0, 0, time.Local).UnixMilli()
	tests := []struct {
		name     string
		reporter string
		want     string
	}{
		{name: "task started by a schedule", reporter: "schedule:hourly-loop", want: " · Scheduled hourly-loop · Dec 28 8:00 PM"},
		{name: "task a person or agent created", reporter: "user", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := scheduledCaption(tt.reporter, at); got != tt.want {
				t.Errorf("scheduledCaption(%q)\n Recv: %#v\n Want %#v", tt.reporter, got, tt.want)
			}
		})
	}
}

func TestScheduleSummaryListsEachScheduleWithItsNextRun(t *testing.T) {
	next := time.Date(2026, 12, 28, 21, 0, 0, 0, time.Local).UnixMilli()
	hourly := storage.TaskSchedule{Name: "hourly-loop", Title: "SRE hourly loop", Cron: "0 * * * *", Timezone: "America/New_York", Enabled: true, NextRunAt: &next}
	paused := hourly
	paused.Name, paused.Enabled = "nightly", false
	tests := []struct {
		name      string
		schedules []storage.TaskSchedule
		want      string
	}{
		{name: "no schedules", want: ""},
		{name: "enabled schedule", schedules: []storage.TaskSchedule{hourly}, want: "Scheduled hourly-loop · SRE hourly loop · 0 * * * * America/New_York · next Dec 28 9:00 PM"},
		{name: "paused schedule on its own line", schedules: []storage.TaskSchedule{hourly, paused}, want: "Scheduled hourly-loop · SRE hourly loop · 0 * * * * America/New_York · next Dec 28 9:00 PM\nScheduled nightly · SRE hourly loop · 0 * * * * America/New_York · paused"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := scheduleSummary(tt.schedules); got != tt.want {
				t.Errorf("scheduleSummary()\n Recv: %#v\n Want %#v", got, tt.want)
			}
		})
	}
}

func TestCollapseScheduledRunsKeepsOneTaskPerSchedule(t *testing.T) {
	run := func(id, status string, created int64) storage.TaskSummary {
		return storage.TaskSummary{ID: id, Status: status, Reporter: "schedule:hourly-loop", CreatedAt: created}
	}
	other := storage.TaskSummary{ID: "manual", Status: "done", Reporter: "user", CreatedAt: 1}
	tests := []struct {
		name  string
		items []storage.TaskSummary
		want  []string
	}{
		{name: "finished runs collapse to the newest", items: []storage.TaskSummary{run("a", "done", 1), run("b", "done", 2), run("c", "done", 3), other}, want: []string{"c", "manual"}},
		{name: "an earlier run that is still open stays", items: []storage.TaskSummary{run("a", "user_review", 1), run("b", "done", 2), run("c", "in_progress", 3)}, want: []string{"a", "c"}},
		{name: "cancelled runs collapse too", items: []storage.TaskSummary{run("a", "cancelled", 1), run("b", "done", 2)}, want: []string{"b"}},
		{name: "tasks without a schedule are untouched", items: []storage.TaskSummary{other}, want: []string{"manual"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := []string{}
			for _, task := range collapseScheduledRuns(tt.items) {
				got = append(got, task.ID)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("collapseScheduledRuns()\n Recv: %#v\n Want %#v", got, tt.want)
			}
		})
	}
}

func TestScheduleRunLabelDescribesAnOccurrence(t *testing.T) {
	at := time.Date(2026, 12, 28, 20, 0, 0, 0, time.Local).UnixMilli()
	done, detail := "done", "previous run still open"
	tests := []struct {
		name string
		run  storage.TaskScheduleRun
		want string
	}{
		{name: "started run with its task status", run: storage.TaskScheduleRun{ScheduledFor: at, Outcome: "started", TaskStatus: &done}, want: "Dec 28 8:00 PM · started · " + browserStatusLabel("done")},
		{name: "skipped run with its reason", run: storage.TaskScheduleRun{ScheduledFor: at, Outcome: "skipped_overlap", Detail: &detail}, want: "Dec 28 8:00 PM · skipped overlap · previous run still open"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := scheduleRunLabel(tt.run); got != tt.want {
				t.Errorf("scheduleRunLabel()\n Recv: %#v\n Want %#v", got, tt.want)
			}
		})
	}
}
