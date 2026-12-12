package storage

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func presenceStateOf(t *testing.T, s *Store, project, instance string) string {
	t.Helper()
	agents, err := s.Presence(context.Background(), project)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range agents {
		if item.Origin.InstanceID == instance {
			return item.State
		}
	}
	t.Fatalf("no presence for instance %s", instance)
	return ""
}

// A busy session with hours of no agent action is reported stalled by the
// reclaim loop, then its task returns to the queue with an explanatory comment.
func TestStalledBusySessionIsReportedAndReleasedWithComment(t *testing.T) {
	ctx := context.Background()
	s := taskStore(t)
	registry := reminderTestRegistry(t)
	base := time.Now().UTC().Truncate(time.Millisecond).Add(time.Second)
	owner := assignmentOrigin(uuid.NewString(), uuid.NewString(), "codex", "linux")
	task := reminderInProgressTask(t, s, &owner, base.UnixMilli())
	if _, err := s.AddTaskComment(ctx, "tasks", task.ID, "Agent", "agent", "Working notes", nil, &owner); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("UPDATE tasks SET updated_at=? WHERE id=?", base.UnixMilli(), task.ID); err != nil {
		t.Fatal(err)
	}
	tick := func(at time.Time, sequence int64) {
		t.Helper()
		agent := idleAssignmentAgent("tasks", owner, at)
		agent.Busy = true
		reportAssignmentPresence(t, s, at, "stalled", sequence, agent)
		if err := s.ReconcileRouterProgress(ctx, registry, reminderClock(at)); err != nil {
			t.Fatal(err)
		}
	}
	tick(base.Add(time.Minute), 1)
	if state := presenceStateOf(t, s, "tasks", owner.InstanceID); state != "busy" {
		t.Fatalf("active session state %q, want busy", state)
	}
	// Six hours with no agent action: the first tick detects the stall.
	quiet := base.Add(6 * time.Hour)
	tick(quiet, 2)
	assertReclaimValue(t, s, "SELECT status FROM tasks WHERE id=?", "stalled", task.ID)
	if state := presenceStateOf(t, s, "tasks", owner.InstanceID); state != "stalled" {
		t.Fatalf("quiet busy session state %q, want stalled", state)
	}
	tick(quiet.Add(5*time.Minute), 3)
	tick(quiet.Add(10*time.Minute), 4)
	assertReclaimValue(t, s, "SELECT status FROM tasks WHERE id=?", "todo", task.ID)
	assertReclaimValue(t, s, "SELECT owner_origin_json FROM tasks WHERE id=?", nil, task.ID)

	detail, err := s.Task(ctx, "tasks", task.ID)
	if err != nil {
		t.Fatal(err)
	}
	var kept, reason bool
	for _, comment := range detail.Comments {
		kept = kept || comment.Content == "Working notes"
		reason = reason || (comment.AuthorType == "system" && strings.Contains(comment.Content, "No agent action followed two recovery nudges"))
	}
	if !kept || !reason {
		t.Fatalf("release comments: kept=%v reason=%v %+v", kept, reason, detail.Comments)
	}
	// Released work no longer marks the still-busy execution as stalled.
	if state := presenceStateOf(t, s, "tasks", owner.InstanceID); state != "busy" {
		t.Fatalf("released session state %q, want busy", state)
	}
}

// A busy session parked on a recorded question keeps its task for any length
// of quiet time, and presence reports it as waiting rather than busy.
func TestParkedOnQuestionIsKeptAndReportedWaiting(t *testing.T) {
	ctx := context.Background()
	s := taskStore(t)
	registry := reminderTestRegistry(t)
	base := time.Now().UTC().Truncate(time.Millisecond).Add(-41 * time.Hour)
	owner := assignmentOrigin(uuid.NewString(), uuid.NewString(), "claude", "linux")
	task := reminderInProgressTask(t, s, &owner, base.UnixMilli())
	if _, err := s.AskTaskQuestion(ctx, "tasks", task.ID, "Which branch?", nil, &owner); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("UPDATE tasks SET updated_at=? WHERE id=?", base.UnixMilli(), task.ID); err != nil {
		t.Fatal(err)
	}
	for i, offset := range []time.Duration{time.Hour, 20 * time.Hour, 40 * time.Hour, 40*time.Hour + 15*time.Minute} {
		at := base.Add(offset)
		agent := idleAssignmentAgent("tasks", owner, at)
		agent.Busy = true
		reportAssignmentPresence(t, s, at, "parked", int64(i+1), agent)
		if err := s.ReconcileRouterProgress(ctx, registry, reminderClock(at)); err != nil {
			t.Fatal(err)
		}
		assertReclaimValue(t, s, "SELECT status FROM tasks WHERE id=?", "in_progress", task.ID)
		if state := presenceStateOf(t, s, "tasks", owner.InstanceID); state != "waiting" {
			t.Fatalf("parked session state %q at %s, want waiting", state, offset)
		}
	}
	if count := reminderNoticeCount(t, s); count != 0 {
		t.Fatalf("parked task was nudged %d times", count)
	}
	detail, err := s.Task(ctx, "tasks", task.ID)
	if err != nil || detail.Task.OwnerOrigin == nil || *detail.Task.OwnerOrigin != owner || !detail.Task.WaitingOnUser {
		t.Fatalf("parked task lost its owner: %+v %v", detail, err)
	}
}
