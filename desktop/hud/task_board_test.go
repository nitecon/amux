package hud

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	fynetest "fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/tasks/schedule"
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

func TestTaskDelegationNavigation(t *testing.T) {
	project, id := "other", "linked-task"
	tests := []struct {
		name string
		task storage.Task
		want string
	}{
		{"incoming", storage.Task{DelegatedFromProjectIdent: &project, DelegatedFromTaskID: &id}, "Delegated from other"},
		{"outgoing", storage.Task{DelegatedToProjectIdent: &project, DelegatedToTaskID: &id}, "Delegated to other"},
		{"ordinary", storage.Task{}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := newLocalBrowser(t)
			b.showTaskDelegation(tt.task)
			if tt.want == "" {
				if len(b.taskDelegation.Objects) != 0 {
					t.Fatal("ordinary task has delegation link")
				}
				return
			}
			if len(b.taskDelegation.Objects) != 1 {
				t.Fatal("missing delegation link")
			}
			button := b.taskDelegation.Objects[0].(*widget.Button)
			if button.Text != tt.want {
				t.Errorf("link caption\n Recv: %#v\n Want %#v", button.Text, tt.want)
			}
			button.OnTapped()
			if b.selectedProject != project || b.selectedTask != id {
				t.Errorf("navigation\n Recv: %s/%s\n Want %s/%s", b.selectedProject, b.selectedTask, project, id)
			}
			b.showTaskDelegation(storage.Task{})
			if len(b.taskDelegation.Objects) != 0 {
				t.Fatal("stale delegation link")
			}
		})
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

func TestScheduleLabelDescribesAScheduleWithItsNextRun(t *testing.T) {
	next := time.Date(2026, 12, 28, 21, 0, 0, 0, time.Local).UnixMilli()
	hourly := storage.TaskSchedule{Name: "hourly-loop", Title: "SRE hourly loop", Cron: "0 * * * *", Timezone: "America/New_York", Enabled: true, NextRunAt: &next}
	paused := hourly
	paused.Name, paused.Enabled = "nightly", false
	targeted := hourly
	targeted.Hostname = "Defcon2"
	tests := []struct {
		name     string
		schedule storage.TaskSchedule
		want     string
	}{
		{name: "enabled schedule", schedule: hourly, want: "Scheduled hourly-loop · SRE hourly loop · 0 * * * * America/New_York · next Dec 28 9:00 PM"},
		{name: "paused schedule", schedule: paused, want: "Scheduled nightly · SRE hourly loop · 0 * * * * America/New_York · paused"},
		{name: "schedule for one machine", schedule: targeted, want: "Scheduled hourly-loop · SRE hourly loop · 0 * * * * America/New_York · on Defcon2 · next Dec 28 9:00 PM"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := scheduleLabel(tt.schedule); got != tt.want {
				t.Errorf("scheduleLabel()\n Recv: %#v\n Want %#v", got, tt.want)
			}
		})
	}
}

func TestScheduleMachineOptionsListTheProjectMachines(t *testing.T) {
	machine := func(name string) storage.TaskMachineCapacity { return storage.TaskMachineCapacity{Hostname: &name} }
	tests := []struct {
		name     string
		machines []storage.TaskMachineCapacity
		saved    string
		want     []string
	}{
		{name: "no machines", want: []string{scheduleAnyMachine}},
		{name: "one row per machine across providers", machines: []storage.TaskMachineCapacity{machine("zeta"), machine("Alpha"), machine("alpha")}, want: []string{scheduleAnyMachine, "Alpha", "zeta"}},
		{name: "saved machine that is offline stays listed", machines: []storage.TaskMachineCapacity{machine("zeta")}, saved: "offline-box", want: []string{scheduleAnyMachine, "offline-box", "zeta"}},
		{name: "machine without a hostname is left out", machines: []storage.TaskMachineCapacity{{}}, want: []string{scheduleAnyMachine}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := scheduleMachineOptions(tt.machines, tt.saved); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("scheduleMachineOptions(%q)\n Recv: %#v\n Want %#v", tt.saved, got, tt.want)
			}
		})
	}
}

func TestScheduleEditSendsOnlyChangedFields(t *testing.T) {
	saved := storage.TaskSchedule{Name: "hourly", Cron: "0 * * * *", Timezone: "UTC", Hostname: "alpha", Title: "Loop", Specification: "Run it.", Labels: []string{"os:linux", "sre"}}
	text := func(value string) *string { return &value }
	tests := []struct {
		name string
		// savedLabels replaces the saved labels of the case, when set.
		savedLabels                                           []string
		cron, timezone, machine, title, labels, specification string
		want                                                  storage.TaskScheduleUpdate
	}{
		{name: "untouched form", cron: "0 * * * *", timezone: "UTC", machine: "alpha", title: "Loop", labels: "os:linux\nsre", specification: "Run it."},
		{name: "new instruction only", cron: "0 * * * *", timezone: "UTC", machine: "alpha", title: "Loop", labels: "os:linux\nsre", specification: " Run it twice. ",
			want: storage.TaskScheduleUpdate{Specification: text("Run it twice.")}},
		{name: "every field", cron: "@daily", timezone: "America/New_York", machine: "beta", title: "Daily", labels: "os:windows", specification: "Other.",
			want: storage.TaskScheduleUpdate{Cron: text("@daily"), Timezone: text("America/New_York"), Hostname: text("beta"), Title: text("Daily"), Specification: text("Other."), Labels: &[]string{"os:windows"}}},
		{name: "any machine clears the hostname", cron: "0 * * * *", timezone: "UTC", machine: scheduleAnyMachine, title: "Loop", labels: "os:linux\nsre", specification: "Run it.",
			want: storage.TaskScheduleUpdate{Hostname: text("")}},
		{name: "empty labels clear the set", cron: "0 * * * *", timezone: "UTC", machine: "alpha", title: "Loop", labels: " ", specification: "Run it.",
			want: storage.TaskScheduleUpdate{Labels: &[]string{}}},
		{name: "untouched label with a leading space is not rewritten", savedLabels: []string{" os:linux"}, cron: "0 * * * *", timezone: "UTC", machine: "alpha", title: "Daily", labels: " os:linux", specification: "Run it.",
			want: storage.TaskScheduleUpdate{Title: text("Daily")}},
		{name: "edited lines are trimmed", cron: "0 * * * *", timezone: "UTC", machine: "alpha", title: "Loop", labels: " os:linux \n\n sre2 ", specification: "Run it.",
			want: storage.TaskScheduleUpdate{Labels: &[]string{"os:linux", "sre2"}}},
		{name: "editing one label keeps another exactly as saved", savedLabels: []string{" os:linux", "sre"}, cron: "0 * * * *", timezone: "UTC", machine: "alpha", title: "Loop", labels: " os:linux\nops", specification: "Run it.",
			want: storage.TaskScheduleUpdate{Labels: &[]string{" os:linux", "ops"}}},
		{name: "label with a line break stays one label", savedLabels: []string{"two\nlines", "sre"}, cron: "0 * * * *", timezone: "UTC", machine: "alpha", title: "Loop", labels: scheduleLabelText([]string{"two\nlines", "ops"}), specification: "Run it.",
			want: storage.TaskScheduleUpdate{Labels: &[]string{"two\nlines", "ops"}}},
		{name: "removing a label with a line break keeps the labels its lines spell", savedLabels: []string{"note\nos:linux", "note", "os:linux"}, cron: "0 * * * *", timezone: "UTC", machine: "alpha", title: "Loop", labels: "note\nos:linux", specification: "Run it.",
			want: storage.TaskScheduleUpdate{Labels: &[]string{"note", "os:linux"}}},
		{name: "label with a backslash stays apart from one with a line break", savedLabels: []string{`a\nb`, "a\nb"}, cron: "0 * * * *", timezone: "UTC", machine: "alpha", title: "Loop", labels: `a\\nb` + "\nops", specification: "Run it.",
			want: storage.TaskScheduleUpdate{Labels: &[]string{`a\nb`, "ops"}}},
		{name: "editing the end of a label with a backslash keeps one backslash", savedLabels: []string{`team\ops`}, cron: "0 * * * *", timezone: "UTC", machine: "alpha", title: "Loop", labels: `team\\infra`, specification: "Run it.",
			want: storage.TaskScheduleUpdate{Labels: &[]string{`team\infra`}}},
		{name: "editing the end of a label with a line break keeps the line break", savedLabels: []string{"two\nlines"}, cron: "0 * * * *", timezone: "UTC", machine: "alpha", title: "Loop", labels: `two\nwords`, specification: "Run it.",
			want: storage.TaskScheduleUpdate{Labels: &[]string{"two\nwords"}}},
		{name: "label with a comma stays one label", savedLabels: []string{"a,b"}, cron: "0 * * * *", timezone: "UTC", machine: "alpha", title: "Loop", labels: "a,b\nc", specification: "Run it.",
			want: storage.TaskScheduleUpdate{Labels: &[]string{"a,b", "c"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			saved := saved
			if tt.savedLabels != nil {
				saved.Labels = tt.savedLabels
			}
			got := scheduleEdit(saved, tt.cron, tt.timezone, tt.machine, tt.title, tt.labels, tt.specification)
			if !reflect.DeepEqual(got, tt.want) {
				recv, _ := json.Marshal(got)
				want, _ := json.Marshal(tt.want)
				t.Errorf("scheduleEdit()\n Recv: %s\n Want %s", recv, want)
			}
		})
	}
}

// The board row of a schedule and the task a schedule started both open the
// schedule's definition for editing, and Save persists it.
func TestScheduleEditorOpensFromTheBoardAndTheStartedTaskAndSaves(t *testing.T) {
	tests := []struct {
		name string
		open func(t *testing.T, fixture editorBrowserFixture, started string) *scheduleEditor
	}{
		{name: "schedule row on the board", open: func(t *testing.T, fixture editorBrowserFixture, _ string) *scheduleEditor {
			board := fixture.browser.taskBoard
			board.refresh()
			waitBrowser(t, fixture.callbacks, func() bool { return len(board.scheduleItems) == 1 })
			fynetest.Tap(board.schedules.Objects[0].(*widget.Button))
			if len(board.schedules.Objects) != 2 || board.schedules.Objects[1] != board.scheduleEditor.content {
				t.Fatalf("tapping the schedule row did not open its editor: %d objects", len(board.schedules.Objects))
			}
			return board.scheduleEditor
		}},
		{name: "task the schedule started", open: func(t *testing.T, fixture editorBrowserFixture, started string) *scheduleEditor {
			b := fixture.browser
			b.refreshTasks()
			waitBrowser(t, fixture.callbacks, func() bool { return len(b.taskItems) == 3 })
			b.selectTask(started)
			waitBrowser(t, fixture.callbacks, func() bool {
				for _, object := range b.taskSubtasks.Objects {
					if object == b.taskSchedule.content {
						return true
					}
				}
				return false
			})
			return b.taskSchedule
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Each schedule write waits for a value here, so the test sees the form while a save is pending.
			writes := make(chan struct{}, 8)
			fixture := startEditorBrowser(t, func(handler http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodPatch {
						select {
						case <-writes:
						case <-r.Context().Done():
						}
					}
					handler.ServeHTTP(w, r)
				})
			})
			ctx := context.Background()
			now := time.Now().UnixMilli()
			created, err := schedule.Create(ctx, fixture.store, "demo", storage.TaskScheduleInput{Name: "hourly", Cron: "0 * * * *", Title: "Loop", Specification: "Run it.", Labels: []string{"os:linux"}}, now)
			if err != nil {
				t.Fatal(err)
			}
			runs, err := schedule.Reconcile(ctx, fixture.store, *created.NextRunAt)
			if err != nil || len(runs) != 1 || runs[0].TaskID == nil {
				t.Fatalf("start the scheduled task: %+v, %v", runs, err)
			}
			editor := tt.open(t, fixture, *runs[0].TaskID)
			if editor.cron.Text != "0 * * * *" || editor.timezone.Text != "UTC" || editor.machine.Text != "" || editor.title.Text != "Loop" ||
				editor.labels.Text != "os:linux" || editor.specification.Text != "Run it." || editor.toggle.Text != "Pause" {
				t.Fatalf("editor does not show the saved definition: cron=%q timezone=%q machine=%q title=%q labels=%q specification=%q toggle=%q",
					editor.cron.Text, editor.timezone.Text, editor.machine.Text, editor.title.Text, editor.labels.Text, editor.specification.Text, editor.toggle.Text)
			}
			editor.cron.SetText("30 6 * * *")
			editor.timezone.SetText("America/New_York")
			editor.machine.SetText("Defcon2")
			editor.title.SetText("Morning loop")
			editor.labels.SetText("os:linux\nsre")
			editor.specification.SetText("Run it twice.")
			fynetest.Tap(editor.save)
			for name, field := range map[string]fyne.Disableable{"cron": editor.cron, "timezone": editor.timezone, "machine": editor.machine, "title": editor.title,
				"labels": editor.labels, "task text": editor.specification, "save": editor.save, "toggle": editor.toggle} {
				if !field.Disabled() {
					t.Errorf("%s can still be changed while the save is pending", name)
				}
			}
			writes <- struct{}{}
			var saved storage.TaskSchedule
			waitBrowser(t, fixture.callbacks, func() bool {
				schedules, err := fixture.store.TaskSchedules(ctx, "demo")
				if err != nil || len(schedules) != 1 {
					return false
				}
				saved = schedules[0]
				return editor.saved.UpdatedAt == saved.UpdatedAt && saved.Title == "Morning loop" && len(fixture.browser.taskBoard.scheduleItems) == 1 &&
					fixture.browser.taskBoard.scheduleItems[0].Title == "Morning loop" && !editor.specification.Disabled()
			})
			if editor.message.Text != "Saved. It applies from the next started task." {
				t.Errorf("save confirmation = %q", editor.message.Text)
			}
			if saved.Cron != "30 6 * * *" || saved.Timezone != "America/New_York" || saved.Hostname != "Defcon2" ||
				!reflect.DeepEqual(saved.Labels, []string{"os:linux", "sre"}) || saved.Specification != "Run it twice." || !saved.Enabled {
				t.Fatalf("saved schedule: %+v", saved)
			}
			editor.specification.SetText("Run it three times.")
			writes <- struct{}{}
			fynetest.Tap(editor.toggle)
			waitBrowser(t, fixture.callbacks, func() bool {
				return !editor.saved.Enabled && editor.toggle.Text == "Resume" && !editor.toggle.Disabled()
			})
			if editor.state.Text != "Paused" {
				t.Fatalf("paused editor state = %q", editor.state.Text)
			}
			if editor.specification.Text != "Run it three times." {
				t.Fatalf("pausing replaced the unsaved task text with %q", editor.specification.Text)
			}
			if want := "Paused. The changes typed here are not saved yet: choose Save schedule to apply them."; editor.message.Text != want {
				t.Errorf("pause confirmation with unsaved changes\n Recv: %#v\n Want %#v", editor.message.Text, want)
			}
			if schedules, err := fixture.store.TaskSchedules(ctx, "demo"); err != nil || len(schedules) != 1 || schedules[0].Specification != "Run it twice." || schedules[0].Enabled {
				t.Fatalf("pausing changed more than the state: %+v, %v", schedules, err)
			}
			writes <- struct{}{}
			fynetest.Tap(editor.save)
			waitBrowser(t, fixture.callbacks, func() bool {
				schedules, err := fixture.store.TaskSchedules(ctx, "demo")
				if err != nil || len(schedules) != 1 {
					return false
				}
				saved = schedules[0]
				return saved.Specification == "Run it three times." && !editor.save.Disabled()
			})
			if saved.Enabled || saved.Title != "Morning loop" || saved.Cron != "30 6 * * *" {
				t.Fatalf("schedule saved after pausing: %+v", saved)
			}
			writes <- struct{}{}
			fynetest.Tap(editor.toggle)
			waitBrowser(t, fixture.callbacks, func() bool { return editor.saved.Enabled && !editor.toggle.Disabled() })
			if editor.message.Text != "Resumed." {
				t.Errorf("resume confirmation without unsaved changes = %q", editor.message.Text)
			}
		})
	}
}

func TestScheduleWriteDiscardsATaskDetailReadThatBeganBeforeIt(t *testing.T) {
	tests := []struct {
		name string
		// write changes the schedule and reports when the answer has arrived.
		write func(t *testing.T, fixture editorBrowserFixture, editor *scheduleEditor) func() bool
		want  func(editor *scheduleEditor) bool
	}{
		{name: "title saved in the task's editor", write: func(_ *testing.T, _ editorBrowserFixture, editor *scheduleEditor) func() bool {
			editor.title.SetText("Morning loop")
			fynetest.Tap(editor.save)
			return func() bool { return editor.saved.Title == "Morning loop" && !editor.save.Disabled() }
		}, want: func(editor *scheduleEditor) bool {
			return editor.saved.Title == "Morning loop" && editor.title.Text == "Morning loop"
		}},
		{name: "schedule paused from the board", write: func(t *testing.T, fixture editorBrowserFixture, _ *scheduleEditor) func() bool {
			board := fixture.browser.taskBoard
			fynetest.Tap(board.schedules.Objects[0].(*widget.Button))
			fynetest.Tap(board.scheduleEditor.toggle)
			return func() bool { return !board.scheduleEditor.saved.Enabled && !board.scheduleEditor.toggle.Disabled() }
		}, want: func(editor *scheduleEditor) bool { return !editor.saved.Enabled && editor.toggle.Text == "Resume" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Once armed, the next read of the project's machines waits for release.
			var armed atomic.Bool
			held, release, served := make(chan struct{}), make(chan struct{}), make(chan struct{})
			fixture := startEditorBrowser(t, func(handler http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					hold := strings.HasSuffix(r.URL.Path, "/task-targets") && armed.CompareAndSwap(true, false)
					if hold {
						close(held)
						select {
						case <-release:
						case <-r.Context().Done():
						}
					}
					handler.ServeHTTP(w, r)
					if hold {
						close(served)
					}
				})
			})
			ctx := context.Background()
			b := fixture.browser
			created, err := schedule.Create(ctx, fixture.store, "demo", storage.TaskScheduleInput{Name: "hourly", Cron: "0 * * * *", Title: "Loop", Specification: "Run it."}, time.Now().UnixMilli())
			if err != nil {
				t.Fatal(err)
			}
			runs, err := schedule.Reconcile(ctx, fixture.store, *created.NextRunAt)
			if err != nil || len(runs) != 1 || runs[0].TaskID == nil {
				t.Fatalf("start the scheduled task: %+v, %v", runs, err)
			}
			b.refreshTasks()
			b.taskBoard.refresh()
			waitBrowser(t, fixture.callbacks, func() bool {
				return len(b.taskItems) == 3 && len(b.taskBoard.scheduleItems) == 1 && !b.taskBoard.loading
			})
			b.selectTask(*runs[0].TaskID)
			editor := b.taskSchedule
			shown := func() bool {
				for _, object := range b.taskSubtasks.Objects {
					if object == editor.content {
						return true
					}
				}
				return false
			}
			waitBrowser(t, fixture.callbacks, shown)

			armed.Store(true)
			b.refreshTaskDetail()
			select {
			case <-held:
			case <-time.After(5 * time.Second):
				t.Fatal("the task detail read never asked for the project's machines")
			}
			waitBrowser(t, fixture.callbacks, tt.write(t, fixture, editor))
			waitBrowser(t, fixture.callbacks, func() bool { return tt.want(editor) })
			editor.specification.SetText("Typed after the write.")
			close(release)
			<-served
			fixture.callbacks.wait(200*time.Millisecond, func() bool { return false })
			if !shown() || !tt.want(editor) {
				t.Errorf("the read that began before the write replaced the saved schedule: %+v, title %q, toggle %q", editor.saved, editor.title.Text, editor.toggle.Text)
			}
			if got, want := editor.specification.Text, "Typed after the write."; got != want {
				t.Errorf("task text typed after the write\n Recv: %#v\n Want %#v", got, want)
			}
		})
	}
}

func TestScheduleWriteAnsweredAfterAnotherScheduleOpensStillRefreshesTheBoard(t *testing.T) {
	tests := []struct {
		name string
		// write starts a change to schedule alpha from its open editor.
		write func(editor *scheduleEditor)
		saved func(alpha storage.TaskSchedule) bool
	}{
		{name: "pause", write: func(editor *scheduleEditor) { fynetest.Tap(editor.toggle) },
			saved: func(alpha storage.TaskSchedule) bool { return !alpha.Enabled }},
		{name: "title", write: func(editor *scheduleEditor) { editor.title.SetText("Alpha loop"); fynetest.Tap(editor.save) },
			saved: func(alpha storage.TaskSchedule) bool { return alpha.Title == "Alpha loop" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			writes := make(chan struct{})
			fixture := startEditorBrowser(t, func(handler http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					handler.ServeHTTP(w, r)
					if r.Method == http.MethodPatch {
						// The write is committed; its answer waits.
						select {
						case <-writes:
						case <-r.Context().Done():
						}
					}
				})
			})
			ctx := context.Background()
			for _, name := range []string{"alpha", "beta"} {
				if _, err := schedule.Create(ctx, fixture.store, "demo", storage.TaskScheduleInput{Name: name, Cron: "0 * * * *", Title: "Loop " + name, Specification: "Run it."}, time.Now().UnixMilli()); err != nil {
					t.Fatal(err)
				}
			}
			board := fixture.browser.taskBoard
			board.refresh()
			waitBrowser(t, fixture.callbacks, func() bool { return len(board.scheduleItems) == 2 && !board.loading })
			if board.scheduleItems[0].Name != "alpha" {
				t.Fatalf("schedules are not listed by name: %+v", board.scheduleItems)
			}
			editor := board.scheduleEditor
			fynetest.Tap(board.schedules.Objects[0].(*widget.Button))
			tt.write(editor)
			// Rows are alpha, alpha's editor, beta.
			fynetest.Tap(board.schedules.Objects[2].(*widget.Button))
			if editor.saved.Name != "beta" {
				t.Fatalf("the editor shows %q after opening beta", editor.saved.Name)
			}
			close(writes)
			waitBrowser(t, fixture.callbacks, func() bool {
				return !board.loading && len(board.scheduleItems) == 2 && tt.saved(board.scheduleItems[0]) && !editor.save.Disabled()
			})
			if editor.saved.Name != "beta" || editor.title.Text != "Loop beta" || !editor.saved.Enabled || editor.toggle.Text != "Pause" || editor.message.Visible() {
				t.Errorf("alpha's answer reached beta's form: saved %+v, title %q, toggle %q, message %q shown %v",
					editor.saved, editor.title.Text, editor.toggle.Text, editor.message.Text, editor.message.Visible())
			}
		})
	}
}

func TestBoardScheduleListScrollsToALowerRowAndTheOpenForm(t *testing.T) {
	schedules := make([]storage.TaskSchedule, 14)
	for i := range schedules {
		schedules[i] = storage.TaskSchedule{Name: fmt.Sprintf("loop-%02d", i), Cron: "0 * * * *", Timezone: "UTC", Title: "Loop", Specification: "Run it.", Enabled: true}
	}
	tests := []struct {
		name string
		open string
		// target is what the operator must be able to reach.
		target func(board *taskBoard) fyne.CanvasObject
	}{
		{name: "last row with no editor open", target: func(board *taskBoard) fyne.CanvasObject {
			return board.schedules.Objects[len(board.schedules.Objects)-1]
		}},
		{name: "save button of the last schedule's form", open: "loop-13", target: func(board *taskBoard) fyne.CanvasObject { return board.scheduleEditor.save }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			board := newLocalBrowser(t).taskBoard
			board.openSchedule = tt.open
			board.showSchedules(schedules, nil)
			window := fynetest.NewWindow(board.content)
			t.Cleanup(window.Close)
			window.Resize(fyne.NewSize(900, 480))
			view := board.scheduleView
			if got := board.schedules.MinSize().Height; got <= view.Size().Height {
				t.Fatalf("the schedule list (%v high) fits its view (%v high); the case needs a longer list", got, view.Size().Height)
			}
			if lanes := board.lanes[0].list.Size().Height; lanes < 100 {
				t.Errorf("the task lanes are left %v high", lanes)
			}
			view.ScrollToBottom()
			driver := fyne.CurrentApp().Driver()
			target := tt.target(board)
			top := driver.AbsolutePositionForObject(target).Y - driver.AbsolutePositionForObject(view).Y
			if top < 0 || top+target.Size().Height > view.Size().Height {
				t.Errorf("target spans %v to %v of a view %v high after scrolling to the end", top, top+target.Size().Height, view.Size().Height)
			}
		})
	}
}

func TestScheduleEditorKeepsTypedEditsAcrossARefresh(t *testing.T) {
	editor := newLocalBrowser(t).taskBoard.scheduleEditor
	saved := storage.TaskSchedule{Name: "hourly", Cron: "0 * * * *", Timezone: "UTC", Title: "Loop", Specification: "Run it.", Enabled: true, UpdatedAt: 1}
	next := int64(2)
	advanced, edited, other := saved, saved, saved
	advanced.NextRunAt = &next
	edited.Specification, edited.UpdatedAt = "Changed elsewhere.", 2
	other.Name = "nightly"
	tests := []struct {
		name    string
		refresh storage.TaskSchedule
		want    string
	}{
		{name: "same saved definition", refresh: saved, want: "Typed."},
		{name: "same definition after an occurrence", refresh: advanced, want: "Typed."},
		{name: "definition saved elsewhere", refresh: edited, want: "Changed elsewhere."},
		{name: "another schedule", refresh: other, want: "Run it."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			editor.show("demo", saved, nil)
			editor.specification.SetText("Typed.")
			editor.show("demo", tt.refresh, nil)
			if got := editor.specification.Text; got != tt.want {
				t.Errorf("specification after refresh\n Recv: %#v\n Want %#v", got, tt.want)
			}
			editor.show("other", storage.TaskSchedule{}, nil)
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
