package storage

import (
	"context"
	"encoding/json"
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

// releasedTask has owner, online on host, start a task and give it back.
func releasedTask(t *testing.T, s *Store, owner agent.Origin, host string, now time.Time) *Task {
	t.Helper()
	ctx := context.Background()
	reportAssignmentPresence(t, s, now, "workers", 1, hostAgent(owner, host, now))
	task := makeTask(t, s, nil)
	for _, status := range []string{"in_progress", "todo"} {
		if _, err := s.TransitionTask(ctx, "tasks", task.ID, status, &owner); err != nil {
			t.Fatal(err)
		}
	}
	return task
}

func reconcileTimes(t *testing.T, s *Store, now time.Time, times int) {
	t.Helper()
	for range times {
		if err := s.ReconcileAssignments(context.Background(), now); err != nil {
			t.Fatal(err)
		}
	}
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

func waitingNotes(t *testing.T, s *Store, id string) []string {
	t.Helper()
	got, err := s.Task(context.Background(), "tasks", id)
	if err != nil {
		t.Fatal(err)
	}
	var notes []string
	for _, comment := range got.Comments {
		if comment.AuthorType == "system" && strings.HasPrefix(comment.Content, "Waiting unassigned") {
			notes = append(notes, comment.Content)
		}
	}
	return notes
}

// A pool worker has a new instance after every run. Its release must still
// keep the task away from it, and send it to another session when one is free.
func TestReleaseExcludesSessionAcrossInstances(t *testing.T) {
	s := taskStore(t)
	now := time.UnixMilli(1_800_000_000_000)
	releaser := *taskActor()
	task := releasedTask(t, s, releaser, "mac", now)
	releaser.InstanceID = uuid.NewString()
	other := assignmentOrigin(uuid.NewString(), uuid.NewString(), "claude", "linux")

	busy := hostAgent(other, "linux-box", now)
	busy.Busy = true
	reportAssignmentPresence(t, s, now, "workers", 2, hostAgent(releaser, "mac", now), busy)
	reconcileTimes(t, s, now, 3)
	if owner := taskOwnerSession(t, s, task.ID); owner != "" {
		t.Fatalf("released task bounced back to %s", owner)
	}
	if notes := waitingNotes(t, s, task.ID); len(notes) != 1 || !strings.Contains(notes[0], "host mac released it") {
		t.Fatalf("want one waiting note naming the host, got %q", notes)
	}

	reportAssignmentPresence(t, s, now, "workers", 3, hostAgent(releaser, "mac", now), hostAgent(other, "linux-box", now))
	reconcileTimes(t, s, now, 1)
	if owner := taskOwnerSession(t, s, task.ID); owner != other.SessionID {
		t.Fatalf("owner=%q, want the other session", owner)
	}
}

// With only the releasing host online the task waits; it is not handed back
// while the reason stands. A user comment lifts the release.
func TestReleasedTaskWaitsWhenOnlyTheReleasingHostIsOnline(t *testing.T) {
	s := taskStore(t)
	ctx := context.Background()
	now := time.UnixMilli(1_800_000_000_000)
	releaser := *taskActor()
	task := releasedTask(t, s, releaser, "Mac", now)
	releaser.InstanceID = uuid.NewString()
	sameHost := assignmentOrigin(uuid.NewString(), uuid.NewString(), "claude", "linux")
	reportAssignmentPresence(t, s, now, "workers", 2, hostAgent(releaser, "Mac", now), hostAgent(sameHost, "mac", now))
	reconcileTimes(t, s, now, 3)
	if owner := taskOwnerSession(t, s, task.ID); owner != "" {
		t.Fatalf("task went back to %s on the releasing host", owner)
	}
	notes := waitingNotes(t, s, task.ID)
	if len(notes) != 1 || !strings.Contains(notes[0], "No eligible agent is online") {
		t.Fatalf("want one waiting note after repeated reconciliation, got %q", notes)
	}

	// Another agent's comment does not lift it.
	if _, err := s.AddTaskComment(ctx, "tasks", task.ID, sameHost.SessionID, "agent", "I could look at this.", nil, &sameHost); err != nil {
		t.Fatal(err)
	}
	reconcileTimes(t, s, now, 2)
	if owner := taskOwnerSession(t, s, task.ID); owner != "" {
		t.Fatalf("an agent comment lifted the release: owner=%s", owner)
	}
	if _, err := s.AddTaskComment(ctx, "tasks", task.ID, "user", "user", "The toolchain is installed now.", nil, nil); err != nil {
		t.Fatal(err)
	}
	reconcileTimes(t, s, now, 1)
	if owner := taskOwnerSession(t, s, task.ID); owner == "" {
		t.Fatal("a user comment did not lift the release")
	}
}

// The releasing session may still take the task back on purpose, and a person
// may assign it there; an agent handoff or stall recovery may not.
func TestExplicitChoicesOverrideAReleaseButAutomaticPathsDoNot(t *testing.T) {
	s := taskStore(t)
	ctx := context.Background()
	now := time.UnixMilli(1_800_000_000_000)
	releaser := *taskActor()
	task := releasedTask(t, s, releaser, "mac", now)
	current, err := s.Task(ctx, "tasks", task.ID)
	if err != nil {
		t.Fatal(err)
	}
	sameHost := assignmentOrigin(uuid.NewString(), uuid.NewString(), "claude", "linux")
	reportAssignmentPresence(t, s, now, "workers", 2, hostAgent(releaser, "mac", now), hostAgent(sameHost, "mac", now))
	for _, automatic := range []bool{true, false} {
		reason, err := hostEligibility(ctx, s.db, &current.Task, sameHost, automatic)
		if err != nil || (reason != "") != automatic {
			t.Fatalf("automatic=%v reason=%q err=%v", automatic, reason, err)
		}
	}
	windows := sameHost
	windows.OS = "windows"
	current.Task.Labels = append(current.Task.Labels, "os:linux")
	if reason, err := hostEligibility(ctx, s.db, &current.Task, windows, false); err != nil || reason == "" {
		t.Fatalf("an explicit choice overrode the required OS: %q %v", reason, err)
	}
	if _, err := s.TransitionTask(ctx, "tasks", task.ID, "in_progress", &releaser); err != nil {
		t.Fatalf("releasing session could not claim its task back: %v", err)
	}
}

// The exclusion follows the task through its real lifecycle: a host that gave
// the task up is offered neither its review nor its integration, even after
// another host has commented on, submitted and completed review of the work.
func TestReleaseExclusionSurvivesReviewAndIntegration(t *testing.T) {
	s := taskStore(t)
	ctx := context.Background()
	now := time.UnixMilli(1_800_000_000_000)
	if err := s.SetPluginEnabled(ctx, "review", true); err != nil {
		t.Fatal(err)
	}
	releaser := *taskActor()
	task := releasedTask(t, s, releaser, "incapable", now)
	sameHost := assignmentOrigin(uuid.NewString(), uuid.NewString(), "claude", "linux")
	author := assignmentOrigin(uuid.NewString(), uuid.NewString(), "codex", "linux")
	reviewer := assignmentOrigin(uuid.NewString(), uuid.NewString(), "claude", "linux")
	sequence := int64(1)
	report := func(authorBusy, reviewerBusy bool) {
		sequence++
		entries := []PresenceAgent{hostAgent(releaser, "incapable", now), hostAgent(sameHost, "incapable", now), hostAgent(author, "capable", now), hostAgent(reviewer, "other", now)}
		entries[0].Busy = true
		entries[2].Busy, entries[3].Busy = authorBusy, reviewerBusy
		for i := range entries {
			entries[i].ReviewContextClear = true
		}
		reportAssignmentPresence(t, s, now, "workers", sequence, entries...)
	}
	onIncapableHost := func(session string) bool { return session == releaser.SessionID || session == sameHost.SessionID }

	// The capable host takes the work, comments and submits it.
	report(false, true)
	reconcileTimes(t, s, now, 1)
	if owner := taskOwnerSession(t, s, task.ID); owner != author.SessionID {
		t.Fatalf("owner=%q, want the capable author", owner)
	}
	binding := TaskCheckoutBinding{Repository: "example.com/project", Remote: "origin", Branch: "amux/" + task.ID, Prefix: "amux/", DefaultBranch: "main", Published: true}
	if _, err := s.db.ExecContext(ctx, "UPDATE projects SET canonical_remote=? WHERE ident='tasks'", binding.Repository); err != nil {
		t.Fatal(err)
	}
	if _, err := s.BindTaskCheckout(ctx, "tasks", task.ID, binding, &author); err != nil {
		t.Fatal(err)
	}
	sha := strings.Repeat("a", 40)
	comment, err := s.AddTaskComment(ctx, "tasks", task.ID, author.SessionID, "agent", "Work submitted: "+sha+"\n\nFiles:\n- main.go", nil, &author)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateTaskWorkflow(ctx, "tasks", task.ID, TaskWorkflowUpdate{
		Status: "user_review", ReviewAction: ptr("Review the work"), Changeset: json.RawMessage(`["main.go"]`), SubmissionCommentID: comment.ID,
		Submission: &TaskSubmission{Commit: sha, Remote: "origin", Branch: binding.Branch, Target: "main"},
	}, &author); err != nil {
		t.Fatal(err)
	}
	reviews, err := s.TaskReviewChildren(ctx, "tasks", task.ID)
	if err != nil || len(reviews) != 1 {
		t.Fatalf("generated review: %+v %v", reviews, err)
	}

	// Only the incapable host is free: the review waits and says why.
	report(true, true)
	reconcileTimes(t, s, now, 3)
	if owner := taskOwnerSession(t, s, reviews[0].ID); owner != "" {
		t.Fatalf("review went to %s on the host that released its source", owner)
	}
	if notes := waitingNotes(t, s, reviews[0].ID); len(notes) != 1 {
		t.Fatalf("want one waiting note on the review, got %q", notes)
	}
	report(true, false)
	reconcileTimes(t, s, now, 1)
	if owner := taskOwnerSession(t, s, reviews[0].ID); owner != reviewer.SessionID {
		t.Fatalf("review owner=%q, want the independent reviewer", owner)
	}
	if _, err := s.FinishSubmissionReview(ctx, "tasks", reviews[0].ID, "approved", "Checked the submitted commit.", nil, &reviewer); err != nil {
		t.Fatal(err)
	}
	pending, err := s.Task(ctx, "tasks", task.ID)
	if err != nil || !pending.Task.MergePending || pending.Task.Status != "todo" {
		t.Fatalf("pending merge: %+v %v", pending.Task, err)
	}

	// Integration: again only the incapable host is free, then a capable one.
	report(true, true)
	reconcileTimes(t, s, now, 3)
	if owner := taskOwnerSession(t, s, task.ID); owner != "" {
		t.Fatalf("integration went to %s on the host that released the task", owner)
	}
	report(false, false)
	reconcileTimes(t, s, now, 2)
	if owner := taskOwnerSession(t, s, task.ID); owner == "" || onIncapableHost(owner) {
		t.Fatalf("integration owner=%q, want a session on another host", owner)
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
