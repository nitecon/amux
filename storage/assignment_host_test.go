package storage

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/identity/agent"
)

func hostAgent(origin agent.Origin, host string, now time.Time) PresenceAgent {
	entry := idleAssignmentAgent("tasks", origin, now)
	entry.Hostname = &host
	return entry
}

func releasedTask(t *testing.T, s *Store, owner agent.Origin) *Task {
	t.Helper()
	ctx := context.Background()
	task := makeTask(t, s, nil)
	for _, status := range []string{"in_progress", "todo"} {
		if _, err := s.TransitionTask(ctx, "tasks", task.ID, status, &owner); err != nil {
			t.Fatal(err)
		}
	}
	return task
}

func taskOwnerSession(t *testing.T, s *Store, id string) string {
	t.Helper()
	got, err := s.Task(context.Background(), "tasks", id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Task.OwnerOrigin == nil {
		return ""
	}
	return got.Task.OwnerOrigin.SessionID
}

// A pool worker has a new instance after every run. Its release must still
// keep the task away from it while another session is online.
func TestReleaseExcludesSessionAcrossInstancesWhileAnotherSessionIsOnline(t *testing.T) {
	s := taskStore(t)
	ctx := context.Background()
	now := time.UnixMilli(1_800_000_000_000)
	releaser := *taskActor()
	task := releasedTask(t, s, releaser)
	releaser.InstanceID = uuid.NewString()
	other := assignmentOrigin(uuid.NewString(), uuid.NewString(), "claude", "linux")

	busy := hostAgent(other, "mac", now)
	busy.Busy = true
	reportAssignmentPresence(t, s, now, "workers", 1, hostAgent(releaser, "mac", now), busy)
	if err := s.ReconcileAssignments(ctx, now); err != nil {
		t.Fatal(err)
	}
	if owner := taskOwnerSession(t, s, task.ID); owner != "" {
		t.Fatalf("released task bounced back to %s", owner)
	}

	reportAssignmentPresence(t, s, now, "workers", 2, hostAgent(releaser, "mac", now), hostAgent(other, "mac", now))
	if err := s.ReconcileAssignments(ctx, now); err != nil {
		t.Fatal(err)
	}
	if owner := taskOwnerSession(t, s, task.ID); owner != other.SessionID {
		t.Fatalf("owner=%q, want the other session", owner)
	}
}

func TestReleaseReturnsToSoleSessionUnderNewInstance(t *testing.T) {
	s := taskStore(t)
	ctx := context.Background()
	now := time.UnixMilli(1_800_000_000_000)
	releaser := *taskActor()
	task := releasedTask(t, s, releaser)
	releaser.InstanceID = uuid.NewString()
	reportAssignmentPresence(t, s, now, "workers", 1, hostAgent(releaser, "mac", now))
	if err := s.ReconcileAssignments(ctx, now); err != nil {
		t.Fatal(err)
	}
	if owner := taskOwnerSession(t, s, task.ID); owner != releaser.SessionID {
		t.Fatalf("owner=%q, want the only session", owner)
	}
}

// A release usually means the host lacks something, so its other sessions
// wait while a session on another host can take the task.
func TestReleaseExcludesHostWhileAnotherHostIsOnline(t *testing.T) {
	s := taskStore(t)
	ctx := context.Background()
	now := time.UnixMilli(1_800_000_000_000)
	releaser := *taskActor()
	task := releasedTask(t, s, releaser)
	sameHost := assignmentOrigin(uuid.NewString(), uuid.NewString(), "claude", "linux")
	otherHost := assignmentOrigin(uuid.NewString(), uuid.NewString(), "claude", "linux")

	away := hostAgent(otherHost, "Capable", now)
	away.Busy = true
	reportAssignmentPresence(t, s, now, "workers", 1, hostAgent(releaser, "incapable", now), hostAgent(sameHost, "Incapable", now), away)
	for range 3 {
		if err := s.ReconcileAssignments(ctx, now); err != nil {
			t.Fatal(err)
		}
	}
	if owner := taskOwnerSession(t, s, task.ID); owner != "" {
		t.Fatalf("task went to %s on the releasing host", owner)
	}

	reportAssignmentPresence(t, s, now, "workers", 2, hostAgent(releaser, "incapable", now), hostAgent(sameHost, "Incapable", now), hostAgent(otherHost, "Capable", now))
	if err := s.ReconcileAssignments(ctx, now); err != nil {
		t.Fatal(err)
	}
	if owner := taskOwnerSession(t, s, task.ID); owner != otherHost.SessionID {
		t.Fatalf("owner=%q, want the session on the other host", owner)
	}
}

func TestReleaseAllowsSameHostSessionWhenNoOtherHostIsOnline(t *testing.T) {
	s := taskStore(t)
	ctx := context.Background()
	now := time.UnixMilli(1_800_000_000_000)
	releaser := *taskActor()
	task := releasedTask(t, s, releaser)
	sameHost := assignmentOrigin(uuid.NewString(), uuid.NewString(), "claude", "linux")
	reportAssignmentPresence(t, s, now, "workers", 1, hostAgent(releaser, "mac", now), hostAgent(sameHost, "mac", now))
	for range 3 {
		if err := s.ReconcileAssignments(ctx, now); err != nil {
			t.Fatal(err)
		}
	}
	if owner := taskOwnerSession(t, s, task.ID); owner != sameHost.SessionID {
		t.Fatalf("owner=%q, want the other session on the same host", owner)
	}
}

// A review of a task honors the releases recorded on that task.
func TestReviewHonorsHostReleaseOfItsSourceTask(t *testing.T) {
	s := taskStore(t)
	ctx := context.Background()
	now := time.UnixMilli(1_800_000_000_000)
	releaser := *taskActor()
	source := releasedTask(t, s, releaser)
	sameHost := assignmentOrigin(uuid.NewString(), uuid.NewString(), "claude", "linux")
	otherHost := assignmentOrigin(uuid.NewString(), uuid.NewString(), "claude", "linux")
	review, err := s.InsertTask(ctx, TaskInsert{Project: "tasks", Title: "Review", Reporter: "fixture", Labels: []string{"task-review", "review-of:" + source.ID}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Park the source so only the review is queued.
	if _, err := s.db.ExecContext(ctx, "UPDATE tasks SET status='user_review' WHERE id=?", source.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, "INSERT OR IGNORE INTO assignment_releases(task_id,session_id,instance_id) VALUES(?,?,?)", source.ID, releaser.SessionID, releaser.InstanceID); err != nil {
		t.Fatal(err)
	}
	clear := func(entry PresenceAgent) PresenceAgent {
		entry.ReviewContextClear = true
		return entry
	}
	gone := hostAgent(releaser, "incapable", now)
	gone.Busy = true
	away := clear(hostAgent(otherHost, "capable", now))
	away.Busy = true
	reportAssignmentPresence(t, s, now, "workers", 1, clear(hostAgent(sameHost, "incapable", now)), away, gone)
	for range 3 {
		if err := s.ReconcileAssignments(ctx, now); err != nil {
			t.Fatal(err)
		}
	}
	if owner := taskOwnerSession(t, s, review.ID); owner != "" {
		t.Fatalf("review went to %s on the host that released its source", owner)
	}
	reportAssignmentPresence(t, s, now, "workers", 2, clear(hostAgent(sameHost, "incapable", now)), clear(hostAgent(otherHost, "capable", now)), gone)
	if err := s.ReconcileAssignments(ctx, now); err != nil {
		t.Fatal(err)
	}
	if owner := taskOwnerSession(t, s, review.ID); owner != otherHost.SessionID {
		t.Fatalf("owner=%q, want the session on the other host", owner)
	}
}

// A task queued for a busy session is taken by that session under whatever
// instance it has once free, ahead of older unowned work.
func TestQueuedSessionTaskSurvivesInstanceChangeAndComesFirst(t *testing.T) {
	ctx := context.Background()
	now := time.UnixMilli(1_800_000_000_000)
	s, task, _, target := reassignmentFixture(t, nil, now)
	older := makeTask(t, s, nil)
	setTaskCreatedAt(t, s, older, 1)
	if _, err := s.AssignTaskFromUser(ctx, "tasks", task.ID, target, now); err != nil {
		t.Fatal(err)
	}
	rotated := target.Origin
	rotated.InstanceID = uuid.NewString()
	reportAssignmentPresence(t, s, now, "workers", 1, idleAssignmentAgent("tasks", rotated, now))
	if err := s.ReconcileAssignments(ctx, now); err != nil {
		t.Fatal(err)
	}
	got, err := s.Task(ctx, "tasks", task.ID)
	if err != nil || got.Task.Status != "in_progress" || got.Task.OwnerOrigin == nil || *got.Task.OwnerOrigin != rotated {
		t.Fatalf("queued task not started by the session's new instance: %+v %v", got.Task, err)
	}
	if owner := taskOwnerSession(t, s, older.ID); owner != "" {
		t.Fatalf("older unowned task was taken first by %s", owner)
	}
}

func TestQueuedTaskForOfflineSessionReturnsToQueue(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	s, task, _, target := reassignmentFixture(t, nil, now)
	registry := reminderTestRegistry(t)
	if _, err := s.AssignTaskFromUser(ctx, "tasks", task.ID, target, now); err != nil {
		t.Fatal(err)
	}
	reportAssignmentPresence(t, s, now, "workers", 1, idleAssignmentAgent("tasks", target.Origin, now))
	if err := s.ReconcileRouterProgress(ctx, registry, reminderClock(now)); err != nil {
		t.Fatal(err)
	}
	if owner := taskOwnerSession(t, s, task.ID); owner != target.Origin.SessionID {
		t.Fatalf("online session lost its queued task: owner=%q", owner)
	}
	reportAssignmentPresence(t, s, now, "workers", 2)
	if err := s.ReconcileRouterProgress(ctx, registry, reminderClock(now)); err != nil {
		t.Fatal(err)
	}
	got, err := s.Task(ctx, "tasks", task.ID)
	if err != nil || got.Task.Status != "todo" || got.Task.OwnerOrigin != nil || string(got.Task.Routing) != `{"mode":"auto"}` {
		t.Fatalf("task not returned to the queue: %+v %v", got.Task, err)
	}
}

// A task queued behind its owner's current work is not reminded or reclaimed.
func TestQueuedTaskWaitsWhileItsSessionIsWorking(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	s, task, _, target := reassignmentFixture(t, nil, now)
	registry := reminderTestRegistry(t)
	current := reminderInProgressTask(t, s, &target.Origin, now.UnixMilli())
	if _, err := s.AssignTaskFromUser(ctx, "tasks", task.ID, target, now); err != nil {
		t.Fatal(err)
	}
	for i, offset := range []time.Duration{6 * time.Minute, 12 * time.Minute, 18 * time.Minute} {
		at := now.Add(offset)
		entry := idleAssignmentAgent("tasks", target.Origin, at)
		entry.Busy = true
		reportAssignmentPresence(t, s, at, "workers", int64(i+1), entry)
		// The session keeps making progress on its current task.
		if _, err := s.db.ExecContext(ctx, "UPDATE tasks SET updated_at=? WHERE id=?", at.UnixMilli(), current.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.ExecContext(ctx, "DELETE FROM task_progress WHERE task_id=?", current.ID); err != nil {
			t.Fatal(err)
		}
		if err := s.ReconcileRouterProgress(ctx, registry, reminderClock(at)); err != nil {
			t.Fatal(err)
		}
	}
	if owner := taskOwnerSession(t, s, task.ID); owner != target.Origin.SessionID {
		t.Fatalf("queued task was reclaimed from a working session: owner=%q", owner)
	}
	if count := reminderNoticeCount(t, s); count != 0 {
		t.Fatalf("working session was reminded %d times about its queued task", count)
	}
}

func TestTaskWithNoOnlineHostForItsOSWaitsAndSaysWhy(t *testing.T) {
	s := taskStore(t)
	ctx := context.Background()
	now := time.UnixMilli(1_800_000_000_000)
	task, err := s.InsertTask(ctx, TaskInsert{Project: "tasks", Title: "Windows work", Reporter: "fixture", Labels: []string{"os:windows"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	reportAssignmentPresence(t, s, now, "workers", 1, idleAssignmentAgent("tasks", *taskActor(), now))
	for range 3 {
		if err := s.ReconcileAssignments(ctx, now); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.Task(ctx, "tasks", task.ID)
	if err != nil || got.Task.Status != "todo" || got.Task.OwnerOrigin != nil {
		t.Fatalf("task was assigned to a host with the wrong OS: %+v %v", got.Task, err)
	}
	notes := 0
	for _, comment := range got.Comments {
		if comment.AuthorType == "system" && strings.Contains(comment.Content, "requires a windows host") {
			notes++
		}
	}
	if notes != 1 {
		t.Fatalf("want one waiting note, got %d: %+v", notes, got.Comments)
	}
}
