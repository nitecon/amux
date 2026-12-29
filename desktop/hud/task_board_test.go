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
