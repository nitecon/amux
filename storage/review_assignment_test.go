package storage

import (
	"context"
	"sync"
	"testing"
	"time"
)

func reviewAssignmentTask(t *testing.T, s *Store, labels ...string) *Task {
	t.Helper()
	task, err := s.InsertTask(context.Background(), TaskInsert{
		Project: "tasks", Title: "Queued review", Reporter: "fixture", Labels: append([]string{"task-review"}, labels...),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func reviewAssignmentAgent(project, session, instance, provider, os string, now time.Time, clear, busy bool) PresenceAgent {
	agent := idleAssignmentAgent(project, assignmentOrigin(session, instance, provider, os), now)
	agent.ReviewContextClear = clear
	agent.Busy = busy
	return agent
}

func TestReviewsGoOnlyToAnIdleSessionOfTheRequiredProvider(t *testing.T) {
	const (
		codexSession   = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
		codexInstance  = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
		claudeSession  = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
		claudeInstance = "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
	)
	for _, test := range []struct {
		name       string
		claudeOS   string
		claudeBusy bool
		wantOwner  string
	}{
		{name: "required provider receives the review", claudeOS: "linux", wantOwner: claudeSession},
		{name: "busy required provider leaves the review queued", claudeOS: "linux", claudeBusy: true},
		{name: "ineligible required provider leaves the review queued", claudeOS: "windows"},
	} {
		t.Run(test.name, func(t *testing.T) {
			s := taskStore(t)
			ctx := context.Background()
			now := time.UnixMilli(1_800_000_000_000)
			task := reviewAssignmentTask(t, s, "review-provider:claude", "os:linux")
			reportAssignmentPresence(t, s, now, "workers", 1,
				reviewAssignmentAgent("tasks", codexSession, codexInstance, "codex", "linux", now, true, false),
				reviewAssignmentAgent("tasks", claudeSession, claudeInstance, "claude", test.claudeOS, now, false, test.claudeBusy),
			)
			for range 2 {
				if err := s.ReconcileAssignments(ctx, now); err != nil {
					t.Fatal(err)
				}
			}
			got, err := s.Task(ctx, "tasks", task.ID)
			if err != nil || got == nil {
				t.Fatalf("review = %+v, %v", got, err)
			}
			if test.wantOwner == "" {
				if got.Task.Status != "todo" || got.Task.OwnerOrigin != nil || got.Task.OwnerAgentID != nil {
					t.Fatalf("review without an eligible reviewer must stay unowned in todo: %+v", got.Task)
				}
				return
			}
			if got.Task.Status != "in_progress" || got.Task.OwnerOrigin == nil || got.Task.OwnerOrigin.SessionID != test.wantOwner {
				t.Fatalf("review owner = %+v (%s); want session %s", got.Task.OwnerOrigin, got.Task.Status, test.wantOwner)
			}
		})
	}
}

func TestReviewAssignmentNeverOffersExcludedOrReleasingSession(t *testing.T) {
	s := taskStore(t)
	ctx := context.Background()
	now := time.UnixMilli(1_800_000_000_000)
	author := assignmentOrigin("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", "claude", "linux")
	reviewer := assignmentOrigin("cccccccc-cccc-4ccc-8ccc-cccccccccccc", "dddddddd-dddd-4ddd-8ddd-dddddddddddd", "claude", "linux")
	task := reviewAssignmentTask(t, s, "review-exclude:"+author.SessionID, "review-provider:claude")
	requireQueued := func(when string) {
		t.Helper()
		for range 2 {
			if err := s.ReconcileAssignments(ctx, now); err != nil {
				t.Fatal(err)
			}
		}
		got, err := s.Task(ctx, "tasks", task.ID)
		if err != nil || got == nil || got.Task.Status != "todo" || got.Task.OwnerOrigin != nil || got.Task.OwnerAgentID != nil {
			t.Fatalf("%s: review must stay unowned in todo: %+v, %v", when, got, err)
		}
	}

	authorAgent := reviewAssignmentAgent("tasks", author.SessionID, author.InstanceID, "claude", "linux", now, true, false)
	reportAssignmentPresence(t, s, now, "workers", 1, authorAgent,
		reviewAssignmentAgent("tasks", reviewer.SessionID, reviewer.InstanceID, "claude", "linux", now, true, true))
	requireQueued("the reviewer is busy and only the excluded author is idle")

	reportAssignmentPresence(t, s, now, "workers", 2, authorAgent,
		reviewAssignmentAgent("tasks", reviewer.SessionID, reviewer.InstanceID, "claude", "linux", now, true, false))
	if err := s.ReconcileAssignments(ctx, now); err != nil {
		t.Fatal(err)
	}
	got, err := s.Task(ctx, "tasks", task.ID)
	if err != nil || got == nil || got.Task.Status != "in_progress" || got.Task.OwnerOrigin == nil || got.Task.OwnerOrigin.SessionID != reviewer.SessionID {
		t.Fatalf("eligible reviewer should receive the review: %+v, %v", got, err)
	}

	released, err := s.TransitionTask(ctx, "tasks", task.ID, "todo", &reviewer)
	if err != nil || !hasLabel(released.Labels, "review-exclude:"+reviewer.SessionID) {
		t.Fatalf("release should exclude the releasing reviewer: %+v, %v", released, err)
	}
	requireQueued("the reviewer released and only excluded sessions are idle")
	reportAssignmentPresence(t, s, now, "workers", 3, reviewAssignmentAgent("tasks", reviewer.SessionID, "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee", "claude", "linux", now, true, false))
	requireQueued("only the declining session is online with a new execution")
}

func TestEachOrdinaryAssignmentIsFollowedByAQueuedReview(t *testing.T) {
	s := taskStore(t)
	ctx := context.Background()
	now := time.UnixMilli(1_800_000_000_000)
	first := makeTask(t, s, nil)
	second, err := s.InsertTask(ctx, TaskInsert{Project: "tasks", Title: "Second ordinary", Reporter: "fixture"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	review := reviewAssignmentTask(t, s)
	setTaskCreatedAt(t, s, first, 10)
	setTaskCreatedAt(t, s, second, 20)
	setTaskCreatedAt(t, s, review, 30)
	const (
		codexSession = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
		claudeOne    = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
		claudeTwo    = "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"
	)
	reportAssignmentPresence(t, s, now, "workers", 1,
		reviewAssignmentAgent("tasks", codexSession, "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", "codex", "linux", now, true, false),
		reviewAssignmentAgent("tasks", claudeOne, "dddddddd-dddd-4ddd-8ddd-dddddddddddd", "claude", "linux", now, true, false),
		reviewAssignmentAgent("tasks", claudeTwo, "ffffffff-ffff-4fff-8fff-ffffffffffff", "claude", "linux", now, true, false),
	)
	if err := s.ReconcileAssignments(ctx, now); err != nil {
		t.Fatal(err)
	}
	owners := map[string]bool{}
	for _, task := range []*Task{first, review, second} {
		got, err := s.Task(ctx, "tasks", task.ID)
		if err != nil || got == nil || got.Task.Status != "in_progress" || got.Task.OwnerOrigin == nil {
			t.Fatalf("task %s assignment = %+v, %v", task.ID, got, err)
		}
		if owners[got.Task.OwnerOrigin.SessionID] {
			t.Fatal("one session received more than one task")
		}
		owners[got.Task.OwnerOrigin.SessionID] = true
	}
	var reviewNext bool
	if err := s.db.QueryRowContext(ctx, "SELECT review_next FROM assignment_turns WHERE project='tasks'").Scan(&reviewNext); err != nil || !reviewNext {
		t.Fatalf("ordinary/review/ordinary turns should queue the next review: review_next=%v err=%v", reviewNext, err)
	}
}

func TestOrdinaryAssignmentUsesAnAvailableAgent(t *testing.T) {
	s := taskStore(t)
	ctx := context.Background()
	now := time.UnixMilli(1_800_000_000_000)
	task := makeTask(t, s, nil)
	claude := assignmentOrigin("cccccccc-cccc-4ccc-8ccc-cccccccccccc", "dddddddd-dddd-4ddd-8ddd-dddddddddddd", "claude", "linux")
	codex := taskActor()
	reportAssignmentPresence(t, s, now, "workers", 1,
		idleAssignmentAgent("tasks", claude, now),
		idleAssignmentAgent("tasks", *codex, now),
	)
	if err := s.ReconcileAssignments(ctx, now); err != nil {
		t.Fatal(err)
	}
	got, err := s.Task(ctx, "tasks", task.ID)
	if err != nil || got == nil || got.Task.OwnerOrigin == nil || (*got.Task.OwnerOrigin != *codex && *got.Task.OwnerOrigin != claude) {
		t.Fatalf("ordinary task should go to an available agent: %+v, %v", got, err)
	}
}

func TestCodexKeepsOrdinaryWorkWhenPreferredPeerTakesReview(t *testing.T) {
	s := taskStore(t)
	ctx := context.Background()
	now := time.UnixMilli(1_800_000_000_000)
	ordinary := makeTask(t, s, nil)
	review := reviewAssignmentTask(t, s, "review-provider:claude", "os:linux")
	setTaskCreatedAt(t, s, ordinary, 20)
	setTaskCreatedAt(t, s, review, 10)
	if _, err := s.db.ExecContext(ctx, "INSERT INTO assignment_turns(project,review_next) VALUES('tasks',1)"); err != nil {
		t.Fatal(err)
	}
	codex := taskActor()
	claude := assignmentOrigin("cccccccc-cccc-4ccc-8ccc-cccccccccccc", "dddddddd-dddd-4ddd-8ddd-dddddddddddd", "claude", "linux")
	reportAssignmentPresence(t, s, now, "workers", 1,
		reviewAssignmentAgent("tasks", codex.SessionID, codex.InstanceID, codex.Provider, codex.OS, now, true, false),
		reviewAssignmentAgent("tasks", claude.SessionID, claude.InstanceID, claude.Provider, claude.OS, now, false, false),
	)
	if err := s.ReconcileAssignments(ctx, now); err != nil {
		t.Fatal(err)
	}
	for _, check := range []struct {
		task  *Task
		owner string
	}{{ordinary, codex.SessionID}, {review, claude.SessionID}} {
		got, err := s.Task(ctx, "tasks", check.task.ID)
		if err != nil || got == nil || got.Task.Status != "in_progress" || got.Task.OwnerOrigin == nil || got.Task.OwnerOrigin.SessionID != check.owner {
			t.Fatalf("task %s assignment = %+v, %v; want owner %s", check.task.ID, got, err, check.owner)
		}
	}
}

func TestReviewAssignmentMultiProjectBusyAndConcurrentTicksDoNotDuplicate(t *testing.T) {
	s := taskStore(t)
	ctx := context.Background()
	if err := s.InsertProject(ctx, fixtureProject("other")); err != nil {
		t.Fatal(err)
	}
	now := time.UnixMilli(1_800_000_000_000)
	first := reviewAssignmentTask(t, s)
	other, err := s.InsertTask(ctx, TaskInsert{Project: "other", Title: "Other review", Reporter: "fixture", Labels: []string{"task-review"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	codex := taskActor()
	claude := assignmentOrigin("cccccccc-cccc-4ccc-8ccc-cccccccccccc", "dddddddd-dddd-4ddd-8ddd-dddddddddddd", "claude", "linux")
	reportAssignmentPresence(t, s, now, "workers", 1, idleAssignmentAgent("tasks", *codex, now))
	reportAssignmentPresence(t, s, now, "other-workers", 1, idleAssignmentAgent("other", claude, now))
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- s.ReconcileAssignments(ctx, now)
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	gotFirst, err := s.Task(ctx, "tasks", first.ID)
	if err != nil || gotFirst == nil || gotFirst.Task.Status != "in_progress" || gotFirst.Task.OwnerOrigin == nil || *gotFirst.Task.OwnerOrigin != *codex {
		t.Fatalf("same-project review assignment = %+v, %v", gotFirst, err)
	}
	gotOther, err := s.Task(ctx, "other", other.ID)
	if err != nil || gotOther == nil || gotOther.Task.Status != "in_progress" || gotOther.Task.OwnerOrigin == nil || *gotOther.Task.OwnerOrigin != claude {
		t.Fatalf("other-project review assignment = %+v, %v", gotOther, err)
	}
	var duplicateClaims int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM tasks WHERE status='in_progress' AND id IN(?,?)", first.ID, other.ID).Scan(&duplicateClaims); err != nil || duplicateClaims != 2 {
		t.Fatalf("concurrent ticks left duplicate/missing review claims: count=%d err=%v", duplicateClaims, err)
	}
}

func TestSoleReviewerReleaseSurvivesExclusionLabelAndInstanceChange(t *testing.T) {
	ctx := t.Context()
	s := taskStore(t)
	review := reviewAssignmentTask(t, s, "review-provider:codex")
	owner := *taskActor()
	if _, err := s.TransitionTask(ctx, "tasks", review.ID, "in_progress", &owner); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TransitionTask(ctx, "tasks", review.ID, "todo", &owner); err != nil {
		t.Fatal(err)
	}
	owner.InstanceID = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	now := time.Now()
	reportAssignmentPresence(t, s, now, "workers", 1, reviewPresence(owner, "tasks", now))
	if err := s.ReconcileAssignments(ctx, now); err != nil {
		t.Fatal(err)
	}
	detail, err := s.Task(ctx, "tasks", review.ID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Task.OwnerOrigin != nil {
		t.Fatalf("unchanged review returned to releasing session: %v", detail.Task.OwnerOrigin)
	}
}

// Only a reviewer's own release (or decline) may hard-exclude its session.
// Handoff, reassignment and user requeues must leave the prior owner eligible.
func TestOnlyVoluntaryReviewReleaseAddsHardDecline(t *testing.T) {
	ctx := context.Background()
	now := time.UnixMilli(1_800_000_000_000)
	s := taskStore(t)
	if _, err := s.db.ExecContext(ctx, "UPDATE projects SET kind='adhoc' WHERE ident='tasks'"); err != nil {
		t.Fatal(err)
	}
	first := assignmentOrigin("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", "claude", "linux")
	second := assignmentOrigin("cccccccc-cccc-4ccc-8ccc-cccccccccccc", "dddddddd-dddd-4ddd-8ddd-dddddddddddd", "claude", "linux")
	task := reviewAssignmentTask(t, s)
	declined := func(session string) bool {
		t.Helper()
		got, err := s.Task(ctx, "tasks", task.ID)
		if err != nil || got == nil {
			t.Fatalf("review = %+v, %v", got, err)
		}
		return hasLabel(got.Task.Labels, "review-declined:"+session)
	}

	if _, err := s.TransitionTask(ctx, "tasks", task.ID, "in_progress", &first); err != nil {
		t.Fatal(err)
	}
	registered, err := s.RegisterTarget(ctx, "tasks", TargetRegistration{Origin: second, Generation: "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReassignTask(ctx, "tasks", task.ID, first, registered.Target, now); err != nil {
		t.Fatalf("reassign review: %v", err)
	}
	if declined(first.SessionID) {
		t.Fatal("reassignment must not hard-exclude the previous reviewer")
	}

	if _, err := s.ApplyTaskTransition(ctx, "tasks", task.ID, "todo", nil, TaskTransitionPolicy{HumanRequest: true}); err != nil {
		t.Fatalf("user requeue: %v", err)
	}
	if declined(second.SessionID) {
		t.Fatal("a user requeue must not hard-exclude the owning reviewer")
	}

	if _, err := s.TransitionTask(ctx, "tasks", task.ID, "in_progress", &second); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TransitionTask(ctx, "tasks", task.ID, "todo", &second); err != nil {
		t.Fatal(err)
	}
	if !declined(second.SessionID) || declined(first.SessionID) {
		t.Fatal("only the reviewer's own release should add the hard decline")
	}
}
