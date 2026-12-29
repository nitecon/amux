package storage

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/worker/conversation"
	"github.com/nitecon/amux/worker/identity/agent"
)

func TestTaskProgressTwoPingsRequeueAndAssignAnotherAgent(t *testing.T) {
	ctx := context.Background()
	s := taskStore(t)
	registry := reminderTestRegistry(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	owner := assignmentOrigin(uuid.NewString(), uuid.NewString(), "codex", "linux")
	other := assignmentOrigin(uuid.NewString(), uuid.NewString(), "claude", "linux")
	task := reminderInProgressTask(t, s, &owner, now.UnixMilli())
	conv, err := s.CreateConversation(ctx, "tasks", task.ID, &owner)
	if err != nil {
		t.Fatal(err)
	}
	command, err := s.EnqueueConversationCommand(ctx, "tasks", conv.ID, uuid.NewString(), conversation.Command{Kind: "prompt", Text: "Work"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimConversationCommand(ctx, "tasks", conv.ID, command.ID, &owner); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("UPDATE tasks SET updated_at=? WHERE id=?", now.UnixMilli(), task.ID); err != nil {
		t.Fatal(err)
	}
	for i, offset := range []time.Duration{5*time.Minute - time.Millisecond, 5 * time.Minute, 5 * time.Minute, 10*time.Minute - time.Millisecond, 10 * time.Minute, 15*time.Minute - time.Millisecond, 15 * time.Minute, 15 * time.Minute} {
		at := now.Add(offset)
		// A fresh heartbeat and a permanent busy flag are not progress.
		agent := idleAssignmentAgent("tasks", owner, at)
		agent.LastActivityAt = ptrI64(now.UnixMilli())
		agent.Busy = true
		reportAssignmentPresence(t, s, at, "stalled", int64(i+1), agent)
		event := reminderClock(at)
		if err := s.ReconcileRouterProgress(ctx, registry, event); err != nil {
			t.Fatal(err)
		}
		if err := s.ReconcileRouterProgress(ctx, registry, event); err != nil {
			t.Fatal(err)
		}
		wantStatus, wantPings := "stalled", 1
		if i == 0 {
			wantStatus, wantPings = "in_progress", 0
		}
		if i >= 4 {
			wantPings = 2
		}
		if i >= 6 {
			wantStatus = "todo"
		}
		assertReclaimValue(t, s, "SELECT status FROM tasks WHERE id=?", wantStatus, task.ID)
		if count := reminderNoticeCount(t, s); count != wantPings {
			t.Fatalf("step %d: pings %d want %d", i, count, wantPings)
		}
	}
	assertReclaimValue(t, s, "SELECT COUNT(*) FROM thread_revoked WHERE conversation_id=?", int64(1), conv.ID)
	if _, err := s.TransitionTask(WithConversationFence(ctx, "tasks", conv.ID), "tasks", task.ID, "in_progress", &owner); !errors.Is(err, ErrTaskOwnership) {
		t.Fatalf("revoked task mutation: %v", err)
	}
	if _, err := s.ResumeConversation(ctx, "tasks", conv.ID, owner.InstanceID, &owner); !errors.Is(err, ErrTaskOwnership) {
		t.Fatalf("revoked conversation resumed: %v", err)
	}
	if _, err := s.ClaimConversationCommand(ctx, "tasks", conv.ID, command.ID, &owner); !errors.Is(err, ErrTaskOwnership) {
		t.Fatalf("revoked command claimed: %v", err)
	}
	if _, err := s.FinishConversationCommand(ctx, "tasks", conv.ID, command.ID, "interrupted", &owner); !errors.Is(err, ErrTaskOwnership) {
		t.Fatalf("revoked execution reported a command outcome: %v", err)
	}
	at := now.Add(15 * time.Minute)
	rotated := owner
	rotated.InstanceID = uuid.NewString()
	reportAssignmentPresence(t, s, at, "stalled", 9, idleAssignmentAgent("tasks", rotated, at), idleAssignmentAgent("tasks", other, at))
	if err := s.ReconcileAssignments(ctx, at); err != nil {
		t.Fatal(err)
	}
	detail, err := s.Task(ctx, "tasks", task.ID)
	if err != nil || detail.Task.OwnerOrigin == nil || *detail.Task.OwnerOrigin != other || detail.Task.Status != "in_progress" {
		t.Fatalf("reassignment: %+v %v", detail, err)
	}
}

func TestTaskProgressQueuedReservationNeverBecomesStartedFromOwnerOutput(t *testing.T) {
	s := taskStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	owner := assignmentOrigin(uuid.NewString(), uuid.NewString(), "codex", "linux")
	task := makeTask(t, s, &owner)
	if _, err := s.db.Exec("UPDATE tasks SET updated_at=? WHERE id=?", now.UnixMilli(), task.ID); err != nil {
		t.Fatal(err)
	}
	for i, offset := range []time.Duration{5 * time.Minute, 6 * time.Minute, 10 * time.Minute, 15*time.Minute - time.Millisecond, 15 * time.Minute} {
		at := now.Add(offset)
		agent := idleAssignmentAgent("tasks", owner, at)
		agent.LastActivityAt = ptrI64(at.UnixMilli()) // output on unrelated work
		reportAssignmentPresence(t, s, at, "reserved", int64(i+1), agent)
		if err := s.ReconcileRouterProgress(ctx, reminderTestRegistry(t), reminderClock(at)); err != nil {
			t.Fatal(err)
		}
		assertReclaimValue(t, s, "SELECT status FROM tasks WHERE id=?", "todo", task.ID)
		assertReclaimValue(t, s, "SELECT started_at FROM tasks WHERE id=?", nil, task.ID)
		want := 1
		if i >= 2 {
			want = 2
		}
		if count := reminderNoticeCount(t, s); count != want {
			t.Fatalf("pings=%d want %d", count, want)
		}
	}
	assertReclaimValue(t, s, "SELECT owner_origin_json FROM tasks WHERE id=?", nil, task.ID)
	assertReclaimValue(t, s, "SELECT COUNT(*) FROM task_recovery_sessions WHERE task_id=? AND session_id=?", int64(1), task.ID, owner.SessionID)
	assertReclaimValue(t, s, "SELECT COUNT(*) FROM assignment_releases WHERE task_id=? AND session_id=?", int64(1), task.ID, owner.SessionID)
	at := now.Add(21 * time.Minute)
	reportAssignmentPresence(t, s, at, "reserved", 6, idleAssignmentAgent("tasks", owner, at))
	if err := s.ReconcileAssignments(ctx, at); err != nil {
		t.Fatal(err)
	}
	detail, err := s.Task(ctx, "tasks", task.ID)
	if err != nil || detail.Task.Status != "todo" || detail.Task.OwnerOrigin != nil || detail.Task.StartedAt != nil {
		t.Fatalf("failed reservation was reassigned to its previous owner: %+v %v", detail, err)
	}
}

func TestTaskProgressLegacyClaimsUseTheSameTwoPingRecovery(t *testing.T) {
	for _, kind := range []string{"unowned", "legacy-id", "partial-origin"} {
		t.Run(kind, func(t *testing.T) {
			s := taskStore(t)
			now := time.Now().UTC().Truncate(time.Millisecond)
			task := makeTask(t, s, nil)
			var owner, origin any
			if kind == "legacy-id" {
				owner = "legacy"
			}
			if kind == "partial-origin" {
				origin = `{"session_id":"legacy","instance_id":"old"}`
			}
			if _, err := s.db.Exec("UPDATE tasks SET status='in_progress',updated_at=?,owner_agent_id=?,owner_origin_json=? WHERE id=?", now.UnixMilli(), owner, origin, task.ID); err != nil {
				t.Fatal(err)
			}
			for i := 1; i <= 3; i++ {
				event := reminderClock(now.Add(time.Duration(i) * 5 * time.Minute))
				if err := s.ReconcileRouterProgress(context.Background(), reminderTestRegistry(t), event); err != nil {
					t.Fatal(err)
				}
				if err := s.ReconcileRouterProgress(context.Background(), reminderTestRegistry(t), event); err != nil {
					t.Fatal(err)
				}
				want := "stalled"
				if i == 3 {
					want = "todo"
				}
				assertReclaimValue(t, s, "SELECT status FROM tasks WHERE id=?", want, task.ID)
				assertReclaimValue(t, s, "SELECT COUNT(*) FROM task_comments WHERE task_id=?", int64(i), task.ID)
			}
		})
	}
}

func TestTaskProgressIgnoresForeignExecutionAndPreservesDispatchAuthority(t *testing.T) {
	s := taskStore(t)
	ctx := context.Background()
	now := time.Now()
	owner := assignmentOrigin(uuid.NewString(), uuid.NewString(), "codex", "linux")
	task := reminderInProgressTask(t, s, &owner, now.Add(-5*time.Minute).UnixMilli())
	other := owner
	other.InstanceID = uuid.NewString()
	agent := idleAssignmentAgent("tasks", other, now)
	agent.LastActivityAt = ptrI64(now.UnixMilli())
	reportAssignmentPresence(t, s, now, "foreign", 1, agent)
	if err := s.ReconcileRouterProgress(ctx, reminderTestRegistry(t), reminderClock(now)); err != nil {
		t.Fatal(err)
	}
	assertReclaimValue(t, s, "SELECT status FROM tasks WHERE id=?", "stalled", task.ID)
	if _, err := s.db.Exec("CREATE TABLE task_dispatches(task_id TEXT PRIMARY KEY); INSERT INTO task_dispatches VALUES(?)", task.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.ReconcileRouterProgress(ctx, reminderTestRegistry(t), reminderClock(now.Add(20*time.Minute))); err != nil {
		t.Fatal(err)
	}
	assertReclaimValue(t, s, "SELECT status FROM tasks WHERE id=?", "stalled", task.ID)
	assertReclaimValue(t, s, "SELECT ping_count FROM task_progress WHERE task_id=?", int64(1), task.ID)
}

func TestTaskProgressHonorsDisabledSettingAndRejectsInvalidTicks(t *testing.T) {
	s := taskStore(t)
	ctx := context.Background()
	owner := assignmentOrigin(uuid.NewString(), uuid.NewString(), "codex", "linux")
	task := reminderInProgressTask(t, s, &owner, 0)
	if _, err := s.db.Exec("INSERT INTO settings(key,value) VALUES('plugin.reclaim.enabled','false')"); err != nil {
		t.Fatal(err)
	}
	event := reminderClock(time.Now())
	if err := s.ReconcileRouterProgress(ctx, reminderTestRegistry(t), event); err != nil {
		t.Fatal(err)
	}
	assertReclaimValue(t, s, "SELECT status FROM tasks WHERE id=?", "in_progress", task.ID)
	event.UID = "invalid"
	if err := s.ReconcileRouterProgress(ctx, reminderTestRegistry(t), event); err == nil {
		t.Fatal("invalid tick accepted")
	}
}

func TestTaskProgressPingCountersSurviveRestart(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "progress.sqlite")
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.InsertProject(ctx, fixtureProject("tasks")); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	owner := assignmentOrigin(uuid.NewString(), uuid.NewString(), "codex", "linux")
	task := reminderInProgressTask(t, s, &owner, now.Add(-5*time.Minute).UnixMilli())
	if err := s.ReconcileRouterProgress(ctx, reminderTestRegistry(t), reminderClock(now)); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.ReconcileRouterProgress(ctx, reminderTestRegistry(t), reminderClock(now.Add(5*time.Minute))); err != nil {
		t.Fatal(err)
	}
	assertReclaimValue(t, s, "SELECT ping_count FROM task_progress WHERE task_id=?", int64(2), task.ID)
	if err := s.ReconcileRouterProgress(ctx, reminderTestRegistry(t), reminderClock(now.Add(10*time.Minute-time.Millisecond))); err != nil {
		t.Fatal(err)
	}
	assertReclaimValue(t, s, "SELECT ping_count FROM task_progress WHERE task_id=?", int64(2), task.ID)
	assertReclaimValue(t, s, "SELECT status FROM tasks WHERE id=?", "stalled", task.ID)
	if err := s.ReconcileRouterProgress(ctx, reminderTestRegistry(t), reminderClock(now.Add(10*time.Minute))); err != nil {
		t.Fatal(err)
	}
	assertReclaimValue(t, s, "SELECT status FROM tasks WHERE id=?", "todo", task.ID)
	if count := reminderNoticeCount(t, s); count != 2 {
		t.Fatalf("restart duplicated pings: %d", count)
	}
}

func TestTaskProgressOwnerCommentResumesBeforeSubmission(t *testing.T) {
	s := taskStore(t)
	ctx := context.Background()
	now := time.Now()
	owner := assignmentOrigin(uuid.NewString(), uuid.NewString(), "codex", "linux")
	task := reminderInProgressTask(t, s, &owner, now.Add(-5*time.Minute).UnixMilli())
	if err := s.ReconcileRouterProgress(ctx, reminderTestRegistry(t), reminderClock(now)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddTaskComment(ctx, "tasks", task.ID, owner.SessionID, "agent", "Submitted changes for review", nil, &owner); err != nil {
		t.Fatal(err)
	}
	assertReclaimValue(t, s, "SELECT status FROM tasks WHERE id=?", "in_progress", task.ID)
	status, action := "in_progress", "Review the submitted changes"
	if _, err := s.UpdateTaskWorkflow(ctx, "tasks", task.ID, TaskWorkflowUpdate{Status: "user_review", ExpectedStatus: &status, ReviewAction: &action, Changeset: json.RawMessage(`null`)}, &owner); err != nil {
		t.Fatalf("submission from recovered stalled work failed: %v", err)
	}
	other := assignmentOrigin(uuid.NewString(), uuid.NewString(), "claude", "linux")
	for i := 1; i <= 4; i++ {
		at := now.Add(time.Duration(i) * 5 * time.Minute)
		reportAssignmentPresence(t, s, at, "review", int64(i), idleAssignmentAgent("tasks", other, at))
		if err := s.ReconcileRouterProgress(ctx, reminderTestRegistry(t), reminderClock(at)); err != nil {
			t.Fatal(err)
		}
		if err := s.ReconcileAssignments(ctx, at); err != nil {
			t.Fatal(err)
		}
	}
	detail, err := s.Task(ctx, "tasks", task.ID)
	if err != nil || detail.Task.Status != "user_review" || detail.Task.OwnerOrigin != nil {
		t.Fatalf("recovery resumed a task paused for user review: %+v %v", detail, err)
	}
	if count := reminderNoticeCount(t, s); count != 1 {
		t.Fatalf("recovery sent %d notices, want only the notice before review", count)
	}
}

func TestTaskProgressProviderToolActivityResumesAndResetsPings(t *testing.T) {
	ctx := context.Background()
	s := taskStore(t)
	registry := reminderTestRegistry(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	owner := assignmentOrigin(uuid.NewString(), uuid.NewString(), "codex", "linux")
	task := reminderInProgressTask(t, s, &owner, now.Add(-5*time.Minute).UnixMilli())
	conv, err := s.CreateConversation(ctx, "tasks", task.ID, &owner)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.BindConversationSession(ctx, "tasks", conv.ID, "native", &owner); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("UPDATE tasks SET updated_at=? WHERE id=?", now.Add(-5*time.Minute).UnixMilli(), task.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.ReconcileRouterProgress(ctx, registry, reminderClock(now)); err != nil {
		t.Fatal(err)
	}
	assertReclaimValue(t, s, "SELECT status FROM tasks WHERE id=?", "stalled", task.ID)
	eventID := uuid.NewString()
	if _, err := s.AppendConversationEvent(ctx, "tasks", conv.ID, eventID, conversation.Event{Kind: "tool_call", SessionID: "native", ToolCallID: "read"}, &owner); err != nil {
		t.Fatal(err)
	}
	if err := s.ReconcileRouterProgress(ctx, registry, reminderClock(now.Add(time.Second))); err != nil {
		t.Fatal(err)
	}
	assertReclaimValue(t, s, "SELECT status FROM tasks WHERE id=?", "in_progress", task.ID)
	assertReclaimValue(t, s, "SELECT ping_count FROM task_progress WHERE task_id=?", int64(0), task.ID)
	// Replaying the same event never renews the server receipt timestamp.
	var received int64
	if err := s.db.QueryRow("SELECT created_at FROM amux_thread_events WHERE event_id=?", eventID).Scan(&received); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AppendConversationEvent(ctx, "tasks", conv.ID, eventID, conversation.Event{Kind: "tool_call", SessionID: "native", ToolCallID: "read"}, &owner); err != nil {
		t.Fatal(err)
	}
	if err := s.ReconcileRouterProgress(ctx, registry, reminderClock(time.UnixMilli(received+taskQuietMS))); err != nil {
		t.Fatal(err)
	}
	assertReclaimValue(t, s, "SELECT status FROM tasks WHERE id=?", "stalled", task.ID)
	assertReclaimValue(t, s, "SELECT ping_count FROM task_progress WHERE task_id=?", int64(1), task.ID)
}

func TestTaskProgressNotificationFailureRollsBackStatusAndCounters(t *testing.T) {
	s := taskStore(t)
	now := time.Now()
	owner := assignmentOrigin(uuid.NewString(), uuid.NewString(), "codex", "linux")
	task := reminderInProgressTask(t, s, &owner, now.Add(-5*time.Minute).UnixMilli())
	if _, err := s.db.Exec(`CREATE TRIGGER fail_progress_notification BEFORE INSERT ON router_events WHEN NEW.id='agent.notify' BEGIN SELECT RAISE(ABORT,'injected progress failure'); END`); err != nil {
		t.Fatal(err)
	}
	if err := s.ReconcileRouterProgress(context.Background(), reminderTestRegistry(t), reminderClock(now)); err == nil {
		t.Fatal("expected failure")
	}
	assertReclaimValue(t, s, "SELECT status FROM tasks WHERE id=?", "in_progress", task.ID)
	assertReclaimValue(t, s, "SELECT COUNT(*) FROM task_progress WHERE task_id=?", int64(0), task.ID)
}

func TestAssignmentStartsSessionReservedQueueWithIdleCapacity(t *testing.T) {
	s := taskStore(t)
	ctx := context.Background()
	now := time.Now()
	owner := assignmentOrigin(uuid.NewString(), uuid.NewString(), "codex", "linux")
	task := makeTask(t, s, nil)
	encoded, _ := json.Marshal(owner)
	routing, _ := json.Marshal(sessionTaskRouting{Mode: "session", Target: &RegisteredTargetIdentity{Origin: owner, Generation: owner.InstanceID}})
	if _, err := s.db.Exec("UPDATE tasks SET owner_agent_id=?,owner_origin_json=?,routing_json=? WHERE id=?", owner.SessionID, string(encoded), string(routing), task.ID); err != nil {
		t.Fatal(err)
	}
	reportAssignmentPresence(t, s, now, "ready", 1, idleAssignmentAgent("tasks", owner, now))
	if err := s.ReconcileAssignments(ctx, now); err != nil {
		t.Fatal(err)
	}
	assertReclaimValue(t, s, "SELECT status FROM tasks WHERE id=?", "in_progress", task.ID)
}

func TestTaskProgressOpenQuestionKeepsOwnerUntilAnsweredThenStartsFreshWindow(t *testing.T) {
	ctx := context.Background()
	s := taskStore(t)
	registry := reminderTestRegistry(t)
	// Ticks run in the past so the real-time answer lands after the wait.
	base := time.Now().UTC().Truncate(time.Millisecond).Add(-31 * time.Minute)
	owner := assignmentOrigin(uuid.NewString(), uuid.NewString(), "codex", "linux")
	task := reminderInProgressTask(t, s, &owner, base.UnixMilli())
	conv, err := s.CreateConversation(ctx, "tasks", task.ID, &owner)
	if err != nil {
		t.Fatal(err)
	}
	question, err := s.AskTaskQuestion(ctx, "tasks", task.ID, "Which branch?", nil, &owner)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("UPDATE tasks SET updated_at=? WHERE id=?", base.UnixMilli(), task.ID); err != nil {
		t.Fatal(err)
	}
	tick := func(at time.Time, sequence int64) {
		t.Helper()
		agent := idleAssignmentAgent("tasks", owner, at)
		agent.LastActivityAt = ptrI64(base.UnixMilli())
		reportAssignmentPresence(t, s, at, "waiting", sequence, agent)
		if err := s.ReconcileRouterProgress(ctx, registry, reminderClock(at)); err != nil {
			t.Fatal(err)
		}
	}
	for i, offset := range []time.Duration{5 * time.Minute, 10 * time.Minute, 15 * time.Minute, 30 * time.Minute} {
		tick(base.Add(offset), int64(i+1))
		assertReclaimValue(t, s, "SELECT status FROM tasks WHERE id=?", "in_progress", task.ID)
		if count := reminderNoticeCount(t, s); count != 0 {
			t.Fatalf("waiting task pinged at %s: %d", offset, count)
		}
	}
	detail, err := s.Task(ctx, "tasks", task.ID)
	if err != nil || detail.Task.OwnerOrigin == nil || *detail.Task.OwnerOrigin != owner || !detail.Task.WaitingOnUser {
		t.Fatalf("waiting task lost its owner: %+v %v", detail, err)
	}
	assertReclaimValue(t, s, "SELECT COUNT(*) FROM thread_revoked WHERE conversation_id=?", int64(0), conv.ID)

	answer, err := s.AnswerTaskQuestion(ctx, "tasks", task.ID, question.ID, "Use main")
	if err != nil {
		t.Fatal(err)
	}
	if answer.AuthorType != "user" {
		t.Fatalf("answer is not a user comment: %+v", answer)
	}
	answeredAt := time.UnixMilli(answer.CreatedAt).UTC()
	tick(answeredAt, 5)
	tick(answeredAt.Add(4*time.Minute), 6)
	if count := reminderNoticeCount(t, s); count != 0 {
		t.Fatalf("answer did not start a fresh progress window: %d pings", count)
	}
	tick(answeredAt.Add(6*time.Minute), 7)
	if count := reminderNoticeCount(t, s); count != 1 {
		t.Fatalf("answered task is exempt from recovery: %d pings", count)
	}
	tick(answeredAt.Add(15*time.Minute), 8)
	assertReclaimValue(t, s, "SELECT owner_origin_json FROM tasks WHERE id=?", nil, task.ID)
	assertReclaimValue(t, s, "SELECT status FROM tasks WHERE id=?", "todo", task.ID)
}

func TestProgressParksPreviouslyBlockedReviewWithoutWorker(t *testing.T) {
	ctx := t.Context()
	s := taskStore(t)
	parent := makeTask(t, s, nil)
	if _, err := s.UpdateTaskWorkflow(ctx, "tasks", parent.ID, TaskWorkflowUpdate{Status: "done", Policy: TaskTransitionPolicy{HumanRequest: true}}, nil); err != nil {
		t.Fatal(err)
	}
	review, err := s.InsertTask(ctx, TaskInsert{Project: "tasks", Title: "Review", Reporter: "fixture", ParentID: &parent.ID, Labels: []string{"task-review"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	owner := taskActor()
	if _, err := s.TransitionTask(ctx, "tasks", review.ID, "in_progress", owner); err != nil {
		t.Fatal(err)
	}
	reason := "cannot verify task checkout evidence: parent task " + parent.ID + " has no submitted commit"
	if err := s.SetTaskCheckoutBlock(ctx, "tasks", review.ID, *owner, reason); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AskTaskQuestion(ctx, "tasks", review.ID, CheckoutBlockQuestion(reason), nil, owner); err != nil {
		t.Fatal(err)
	}
	registry := reminderTestRegistry(t)
	var rev int64
	for i := range 2 {
		if err := s.ReconcileRouterProgress(ctx, registry, reminderClock(time.Now())); err != nil {
			t.Fatal(err)
		}
		detail, err := s.Task(ctx, "tasks", review.ID)
		if err != nil {
			t.Fatal(err)
		}
		task := detail.Task
		if task.Status != "user_review" || task.OwnerOrigin != nil || task.WaitingOnUser || task.ReviewAction == nil {
			t.Fatalf("parked review: %+v", task)
		}
		if i == 1 && task.Revision != rev {
			t.Fatalf("review parked twice: revisions %d and %d", rev, task.Revision)
		}
		rev = task.Revision
	}
}

func TestTaskProgressReleasesReservedDelegationWaitingOnItsTarget(t *testing.T) {
	tests := []struct {
		name        string
		kind        string
		wantOwner   bool
		wantNotices int
	}{
		{name: "delegated task waiting on its target loses its reservation", kind: "delegated", wantOwner: false, wantNotices: 0},
		{name: "ordinary reserved task is reminded and kept", kind: "normal", wantOwner: true, wantNotices: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := taskStore(t)
			ctx := context.Background()
			now := time.Now().UTC().Truncate(time.Millisecond)
			owner := assignmentOrigin(uuid.NewString(), uuid.NewString(), "codex", "linux")
			task := makeTask(t, s, &owner)
			if _, err := s.db.Exec("UPDATE tasks SET updated_at=?,kind=? WHERE id=?", now.UnixMilli(), tt.kind, task.ID); err != nil {
				t.Fatal(err)
			}
			at := now.Add(5 * time.Minute)
			reportAssignmentPresence(t, s, at, "reserved", 1, idleAssignmentAgent("tasks", owner, at))
			if err := s.ReconcileRouterProgress(ctx, reminderTestRegistry(t), reminderClock(at)); err != nil {
				t.Fatal(err)
			}
			detail, err := s.Task(ctx, "tasks", task.ID)
			if err != nil {
				t.Fatal(err)
			}
			got := detail.Task.OwnerOrigin != nil
			if got != tt.wantOwner || detail.Task.Status != "todo" || reminderNoticeCount(t, s) != tt.wantNotices {
				t.Errorf("after recovery pass\n Recv: owner=%#v status=%#v notices=%d\n Want owner=%#v status=%#v notices=%d", got, detail.Task.Status, reminderNoticeCount(t, s), tt.wantOwner, "todo", tt.wantNotices)
			}
			// A second pass must not hand the delegated task to another agent.
			later := at.Add(20 * time.Minute)
			if err := s.ReconcileRouterProgress(ctx, reminderTestRegistry(t), reminderClock(later)); err != nil {
				t.Fatal(err)
			}
			if tt.kind == "delegated" {
				assertReclaimValue(t, s, "SELECT owner_origin_json FROM tasks WHERE id=?", nil, task.ID)
				assertReclaimValue(t, s, "SELECT COUNT(*) FROM task_comments WHERE task_id=? AND content LIKE 'This task waits for its delegated task%'", int64(1), task.ID)
			}
		})
	}
}

func TestTaskProgressCIWaitHoldsRecoveryForConnectedOwner(t *testing.T) {
	tests := []struct {
		name       string
		minutes    int
		connected  bool
		wantStatus string
		wantPings  int
	}{
		{name: "declared wait holds a connected owner", minutes: 30, connected: true, wantStatus: "in_progress", wantPings: 0},
		{name: "declared wait does not hold a disconnected owner", minutes: 30, connected: false, wantStatus: "stalled", wantPings: 1},
		{name: "ended wait restores recovery", minutes: 0, connected: true, wantStatus: "stalled", wantPings: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			s := taskStore(t)
			now := time.Now().UTC().Truncate(time.Millisecond)
			owner := assignmentOrigin(uuid.NewString(), uuid.NewString(), "claude", "linux")
			task := reminderInProgressTask(t, s, &owner, now.UnixMilli())
			if err := s.SetTaskCIWait(ctx, "tasks", task.ID, owner, 30); err != nil {
				t.Fatal(err)
			}
			if err := s.SetTaskCIWait(ctx, "tasks", task.ID, owner, tt.minutes); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.Exec("UPDATE tasks SET updated_at=? WHERE id=?", now.UnixMilli(), task.ID); err != nil {
				t.Fatal(err)
			}
			at := now.Add(6 * time.Minute)
			var agents []PresenceAgent
			if tt.connected {
				agents = append(agents, idleAssignmentAgent("tasks", owner, at))
			}
			reportAssignmentPresence(t, s, at, "ci-wait", 1, agents...)
			if err := s.ReconcileRouterProgress(ctx, reminderTestRegistry(t), reminderClock(at)); err != nil {
				t.Fatal(err)
			}
			var status string
			if err := s.db.QueryRow("SELECT status FROM tasks WHERE id=?", task.ID).Scan(&status); err != nil {
				t.Fatal(err)
			}
			if pings := reminderNoticeCount(t, s); status != tt.wantStatus || pings != tt.wantPings {
				t.Errorf("SetTaskCIWait(%d) connected=%v\n Recv: %#v\n Want %#v", tt.minutes, tt.connected, []any{status, pings}, []any{tt.wantStatus, tt.wantPings})
			}
		})
	}
}

func TestSetTaskCIWaitRejectsForeignExecutionAndLongWaits(t *testing.T) {
	ctx := context.Background()
	s := taskStore(t)
	owner := assignmentOrigin(uuid.NewString(), uuid.NewString(), "claude", "linux")
	other := assignmentOrigin(uuid.NewString(), uuid.NewString(), "codex", "linux")
	task := reminderInProgressTask(t, s, &owner, time.Now().UTC().UnixMilli())
	tests := []struct {
		name    string
		actor   agent.Origin
		minutes int
		want    error
	}{
		{name: "another execution", actor: other, minutes: 10, want: ErrTaskOwnership},
		{name: "longer than the limit", actor: owner, minutes: MaxCIWaitMinutes + 1, want: ErrTaskConflict},
		{name: "negative", actor: owner, minutes: -1, want: ErrTaskConflict},
		{name: "owner at the limit", actor: owner, minutes: MaxCIWaitMinutes, want: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := s.SetTaskCIWait(ctx, "tasks", task.ID, tt.actor, tt.minutes); !errors.Is(got, tt.want) {
				t.Errorf("SetTaskCIWait(%d)\n Recv: %#v\n Want %#v", tt.minutes, got, tt.want)
			}
		})
	}
}

func TestTaskCIWaitEndsWithItsClaim(t *testing.T) {
	tests := []struct {
		name   string
		update string
		want   int64
	}{
		{name: "stalling the same claim keeps the wait", update: "UPDATE tasks SET status='stalled' WHERE id=?", want: 1},
		{name: "completion ends the wait", update: "UPDATE tasks SET status='done' WHERE id=?", want: 0},
		{name: "release to the queue ends the wait", update: "UPDATE tasks SET status='todo' WHERE id=?", want: 0},
		{name: "a new start by the same owner ends the wait", update: "UPDATE tasks SET started_at=COALESCE(started_at,0)+1 WHERE id=?", want: 0},
		{name: "an owner change ends the wait", update: "UPDATE tasks SET owner_origin_json=NULL WHERE id=?", want: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := taskStore(t)
			owner := assignmentOrigin(uuid.NewString(), uuid.NewString(), "claude", "linux")
			task := reminderInProgressTask(t, s, &owner, time.Now().UTC().UnixMilli())
			if err := s.SetTaskCIWait(context.Background(), "tasks", task.ID, owner, 60); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.Exec(tt.update, task.ID); err != nil {
				t.Fatal(err)
			}
			var got int64
			if err := s.db.QueryRow("SELECT COUNT(*) FROM task_ci_waits WHERE task_id=?", task.ID).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Errorf("%s\n Recv: %#v\n Want %#v", tt.update, got, tt.want)
			}
		})
	}
}

func TestTaskProgressCIWaitHoldsAnsweredQuestionRecovery(t *testing.T) {
	tests := []struct {
		name       string
		wait       bool
		wantStatus string
	}{
		{name: "answer aging past the window during a live wait keeps the owner", wait: true, wantStatus: "in_progress"},
		{name: "answer aging past the window without a wait requeues", wait: false, wantStatus: "todo"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			s := taskStore(t)
			owner := assignmentOrigin(uuid.NewString(), uuid.NewString(), "claude", "linux")
			task := reminderInProgressTask(t, s, &owner, time.Now().UTC().UnixMilli())
			if _, err := s.CreateConversation(ctx, "tasks", task.ID, &owner); err != nil {
				t.Fatal(err)
			}
			question, err := s.AskTaskQuestion(ctx, "tasks", task.ID, "Which branch?", nil, &owner)
			if err != nil {
				t.Fatal(err)
			}
			answer, err := s.AnswerTaskQuestion(ctx, "tasks", task.ID, question.ID, "Use main")
			if err != nil {
				t.Fatal(err)
			}
			// A question action and its answer can share a millisecond of server time.
			if _, err := s.db.Exec("UPDATE task_events SET created_at=? WHERE json_extract(task_json,'$.id')=? AND json_extract(origin_json,'$.session_id')=?", answer.CreatedAt, task.ID, owner.SessionID); err != nil {
				t.Fatal(err)
			}
			if tt.wait {
				if err := s.SetTaskCIWait(ctx, "tasks", task.ID, owner, 30); err != nil {
					t.Fatal(err)
				}
			}
			at := time.UnixMilli(answer.CreatedAt).UTC().Add(16 * time.Minute)
			reportAssignmentPresence(t, s, at, "ci-wait-answer", 1, idleAssignmentAgent("tasks", owner, at))
			if err := s.ReconcileRouterProgress(ctx, reminderTestRegistry(t), reminderClock(at)); err != nil {
				t.Fatal(err)
			}
			var got string
			if err := s.db.QueryRow("SELECT status FROM tasks WHERE id=?", task.ID).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != tt.wantStatus {
				t.Errorf("wait=%v\n Recv: %#v\n Want %#v", tt.wait, got, tt.wantStatus)
			}
		})
	}
}
