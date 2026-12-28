package storage

import (
	"context"
	"errors"
	"github.com/nitecon/amux/auth"
	"sync"
	"testing"
	"time"

	"github.com/nitecon/amux/worker/identity/agent"
)

func reviewTask(t *testing.T, s *Store, labels []string) *Task {
	t.Helper()
	task, err := s.InsertTask(context.Background(), TaskInsert{
		Project: "tasks", Title: "Review", Reporter: "fixture", Labels: labels,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func reviewProviderSource(t *testing.T, s *Store, provider string) *Task {
	t.Helper()
	source := makeTask(t, s, &agent.Origin{
		SessionID:  "11111111-1111-4111-8111-111111111111",
		InstanceID: "22222222-2222-4222-8222-222222222222",
		Provider:   provider, OS: "linux",
	})
	return source
}

func reviewPresence(origin agent.Origin, project string, now time.Time) PresenceAgent {
	activity := now.Add(-time.Duration(presenceIdleAfter) * time.Millisecond).UnixMilli()
	return PresenceAgent{
		ProjectIdent: project, Origin: origin, AutoAssign: true,
		ReviewContextClear: true, LastActivityAt: &activity,
	}
}

func TestReviewClaimPreferredProviderBlocksWorseClaim(t *testing.T) {
	s := taskStore(t)
	ctx := context.Background()
	now := time.UnixMilli(1_800_000_000_000)
	source := reviewProviderSource(t, s, "codex")
	task := reviewTask(t, s, []string{"task-review", "review-of:" + source.ID, "review-provider:claude"})
	preferred := assignmentOrigin("33333333-3333-4333-8333-333333333333", "44444444-4444-4444-8444-444444444444", "claude", "linux")
	reportAssignmentPresence(t, s, now, "reviewers", 1, reviewPresence(preferred, "tasks", now))
	badClaim := taskActor()
	if _, err := s.TransitionTask(ctx, "tasks", task.ID, "in_progress", badClaim); !errors.Is(err, ErrTaskConflict) {
		t.Fatalf("worse provider claim error = %v, want conflict", err)
	}
	claimed, err := s.TransitionTask(ctx, "tasks", task.ID, "in_progress", &preferred)
	if err != nil || claimed.Status != "in_progress" {
		t.Fatalf("preferred provider claim = %+v, %v", claimed, err)
	}
}

func TestReviewClaimWaitsForOnlinePreferredPeer(t *testing.T) {
	checks := []struct {
		name   string
		mutate func(*PresenceAgent)
	}{
		{name: "busy", mutate: func(p *PresenceAgent) { p.Busy = true }},
		{name: "draft", mutate: func(p *PresenceAgent) { p.Draft = true }},
		{name: "unknown activity", mutate: func(p *PresenceAgent) { p.LastActivityAt = nil }},
		{name: "wrong os", mutate: func(p *PresenceAgent) { p.Origin.OS = "windows" }},
		{name: "other project", mutate: func(p *PresenceAgent) { p.ProjectIdent = "other" }},
	}
	for _, check := range checks {
		t.Run(check.name, func(t *testing.T) {
			s := taskStore(t)
			ctx := context.Background()
			if check.name == "other project" {
				if err := s.InsertProject(ctx, fixtureProject("other")); err != nil {
					t.Fatal(err)
				}
			}
			now := time.UnixMilli(1_800_000_000_000)
			source := reviewProviderSource(t, s, "codex")
			task := reviewTask(t, s, []string{"task-review", "review-of:" + source.ID, "review-provider:claude", "os:linux"})
			preferred := assignmentOrigin("33333333-3333-4333-8333-333333333333", "44444444-4444-4444-8444-444444444444", "claude", "linux")
			report := reviewPresence(preferred, "tasks", now)
			check.mutate(&report)
			reportAssignmentPresence(t, s, now, "reviewers", 1, report, reviewPresence(*taskActor(), "tasks", now))
			_, err := s.TransitionTask(ctx, "tasks", task.ID, "in_progress", taskActor())
			if (err == nil) != (check.name == "other project") {
				t.Fatalf("claim with %s peer: %v", check.name, err)
			}
		})
	}
}

func TestReviewClaimUsesWallClockForPeerLivenessBetweenTicks(t *testing.T) {
	s := taskStore(t)
	ctx := context.Background()
	source := reviewProviderSource(t, s, "codex")
	task := reviewTask(t, s, []string{"task-review", "review-of:" + source.ID, "review-provider:claude"})
	peer := assignmentOrigin("33333333-3333-4333-8333-333333333333", "44444444-4444-4444-8444-444444444444", "claude", "linux")
	staleReportAt := time.Now().Add(-time.Duration(presenceGoneAfter+1_000) * time.Millisecond)
	report := reviewPresence(peer, "tasks", staleReportAt)
	reportAssignmentPresence(t, s, staleReportAt, "reviewers", 1, report)
	reportAssignmentPresence(t, s, time.Now(), "candidate", 1, reviewPresence(*taskActor(), "tasks", time.Now()))
	if _, err := s.TransitionTask(ctx, "tasks", task.ID, "in_progress", taskActor()); err != nil {
		t.Fatalf("expired preferred peer blocked fallback before the next reconciliation tick: %v", err)
	}
}

func TestReviewClaimContributorFallbackAndPreferredIndependentReviewer(t *testing.T) {
	s := taskStore(t)
	ctx := context.Background()
	now := time.UnixMilli(1_800_000_000_000)
	source := reviewProviderSource(t, s, "codex")
	contributor := taskActor()
	reportAssignmentPresence(t, s, now, "candidate", 1, reviewPresence(*contributor, "tasks", now))
	task := reviewTask(t, s, []string{"task-review", "review-of:" + source.ID, "review-provider:claude", "review-exclude:" + contributor.SessionID})
	if _, err := s.TransitionTask(ctx, "tasks", task.ID, "in_progress", contributor); err != nil {
		t.Fatalf("contributor fallback without an available peer: %v", err)
	}
	if _, err := s.TransitionTask(ctx, "tasks", task.ID, "todo", contributor); err != nil {
		t.Fatal(err)
	}
	preferred := assignmentOrigin("33333333-3333-4333-8333-333333333333", "44444444-4444-4444-8444-444444444444", "claude", "linux")
	reportAssignmentPresence(t, s, now, "reviewers", 1, reviewPresence(preferred, "tasks", now))
	if _, err := s.TransitionTask(ctx, "tasks", task.ID, "in_progress", contributor); !errors.Is(err, ErrTaskConflict) {
		t.Fatalf("contributor claim with independent preferred peer error = %v, want conflict", err)
	}
}

func TestReviewClaimLegacyProviderFallbackUsesSourceOwner(t *testing.T) {
	s := taskStore(t)
	ctx := context.Background()
	now := time.UnixMilli(1_800_000_000_000)
	source := reviewProviderSource(t, s, "codex")
	task := reviewTask(t, s, []string{"task-review", "review-of:" + source.ID})
	preferred := assignmentOrigin("33333333-3333-4333-8333-333333333333", "44444444-4444-4444-8444-444444444444", "claude", "linux")
	reportAssignmentPresence(t, s, now, "reviewers", 1, reviewPresence(preferred, "tasks", now))
	if _, err := s.TransitionTask(ctx, "tasks", task.ID, "in_progress", taskActor()); !errors.Is(err, ErrTaskConflict) {
		t.Fatalf("legacy review label did not derive preferred provider: %v", err)
	}
}

func TestReviewClaimExistingOwnerRetrySurvivesBetterPeerAndCanRelease(t *testing.T) {
	s := taskStore(t)
	ctx := context.Background()
	now := time.UnixMilli(1_800_000_000_000)
	source := reviewProviderSource(t, s, "codex")
	task := reviewTask(t, s, []string{"task-review", "review-of:" + source.ID, "review-provider:claude"})
	owner := taskActor()
	reportAssignmentPresence(t, s, now, "candidate", 1, reviewPresence(*owner, "tasks", now))
	if _, err := s.TransitionTask(ctx, "tasks", task.ID, "in_progress", owner); err != nil {
		t.Fatalf("fallback initial claim: %v", err)
	}
	preferred := assignmentOrigin("33333333-3333-4333-8333-333333333333", "44444444-4444-4444-8444-444444444444", "claude", "linux")
	reportAssignmentPresence(t, s, now, "reviewers", 1, reviewPresence(preferred, "tasks", now))
	if _, err := s.TransitionTask(ctx, "tasks", task.ID, "in_progress", owner); err != nil {
		t.Fatalf("existing owner retry re-ranked claim: %v", err)
	}
	if _, err := s.TransitionTask(ctx, "tasks", task.ID, "todo", owner); err != nil {
		t.Fatalf("release review claim: %v", err)
	}
}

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
	slot := 1
	registered, err := s.RegisterTarget(auth.WithEnrolledMachine(ctx, second.InstanceID), "tasks", TargetRegistration{Origin: second, Generation: "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee", Slot: &slot}, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReassignTask(ctx, "tasks", task.ID, first, TaskMachineTarget{MachineID: registered.Agent.MachineID, Provider: second.Provider}, now); err != nil {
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

	activity := now.UnixMilli()
	if _, err := s.ReportPresence(ctx, PresenceReport{Source: "review-successor", Sequence: 1, Agents: []PresenceAgent{
		{ProjectIdent: "tasks", Origin: second, AutoAssign: true, ExecutionIdle: true, ReviewContextClear: true, LastActivityAt: &activity},
	}}, now); err != nil {
		t.Fatal(err)
	}
	if err := s.ReconcileAssignments(ctx, now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TransitionTask(ctx, "tasks", task.ID, "todo", &second); err != nil {
		t.Fatal(err)
	}
	if !declined(second.SessionID) || declined(first.SessionID) {
		t.Fatal("only the reviewer's own release should add the hard decline")
	}
}

func TestReviewFallbackIgnoresChatAgentOfPreferredProvider(t *testing.T) {
	tests := []struct {
		name string
		chat bool
		want error
	}{
		{name: "preferred task agent keeps the review", chat: false, want: ErrTaskConflict},
		{name: "preferred chat agent is not a reviewer", chat: true, want: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := taskStore(t)
			ctx := context.Background()
			now := time.UnixMilli(1_800_000_000_000)
			source := reviewProviderSource(t, s, "codex")
			task := reviewTask(t, s, []string{"task-review", "review-of:" + source.ID, "review-provider:claude"})
			owner := taskActor()
			preferred := assignmentOrigin("33333333-3333-4333-8333-333333333333", "44444444-4444-4444-8444-444444444444", "claude", "linux")
			tx, err := s.db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if _, err := resolveAgent(ctx, tx, "tasks", "review-host", preferred, 0, tt.chat); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			reportAssignmentPresence(t, s, now, "candidate", 1, reviewPresence(*owner, "tasks", now))
			reportAssignmentPresence(t, s, now, "preferred", 1, reviewPresence(preferred, "tasks", now))
			_, got := s.TransitionTask(ctx, "tasks", task.ID, "in_progress", owner)
			if !errors.Is(got, tt.want) {
				t.Errorf("fallback claim beside a preferred peer (chat %v)\n Recv: %#v\n Want %#v", tt.chat, got, tt.want)
			}
		})
	}
}
