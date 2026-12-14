package storage

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
)

func blockedFixture(t *testing.T, base time.Time) (*Store, *Task, string) {
	t.Helper()
	ctx := context.Background()
	s := taskStore(t)
	owner := assignmentOrigin(uuid.NewString(), uuid.NewString(), "codex", "linux")
	task := reminderInProgressTask(t, s, &owner, base.UnixMilli())
	conv, err := s.CreateConversation(ctx, "tasks", task.ID, &owner)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO amux_thread_runs(run_id,task_id,session_id,conversation_id,prompt_id) VALUES(?,?,?,?,?)`, uuid.NewString(), task.ID, owner.SessionID, conv.ID, uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	if err := s.BlockTask(ctx, "tasks", task.ID, owner, "host has no cgo compiler"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("UPDATE tasks SET updated_at=? WHERE id=?", base.UnixMilli(), task.ID); err != nil {
		t.Fatal(err)
	}
	return s, task, conv.ID
}

func blockReason(t *testing.T, s *Store, id string) *string {
	t.Helper()
	detail, err := s.Task(context.Background(), "tasks", id)
	if err != nil {
		t.Fatal(err)
	}
	return detail.Task.CheckoutBlock
}

func TestBlockedTaskKeepsStallMonitorQuietAndFreesSlot(t *testing.T) {
	ctx := context.Background()
	base := time.Now().UTC().Truncate(time.Millisecond).Add(-31 * time.Minute)
	s, task, _ := blockedFixture(t, base)
	owner := *task.OwnerOrigin
	registry := reminderTestRegistry(t)
	for i, offset := range []time.Duration{5 * time.Minute, 10 * time.Minute, 15 * time.Minute, 30 * time.Minute} {
		at := base.Add(offset)
		presence := idleAssignmentAgent("tasks", owner, at)
		presence.LastActivityAt = ptrI64(base.UnixMilli())
		reportAssignmentPresence(t, s, at, "waiting", int64(i+1), presence)
		if err := s.ReconcileRouterProgress(ctx, registry, reminderClock(at)); err != nil {
			t.Fatal(err)
		}
		assertReclaimValue(t, s, "SELECT status FROM tasks WHERE id=?", "in_progress", task.ID)
		if count := reminderNoticeCount(t, s); count != 0 {
			t.Fatalf("blocked task pinged at %s: %d", offset, count)
		}
	}
	detail, err := s.Task(ctx, "tasks", task.ID)
	if err != nil || detail.Task.OwnerOrigin == nil || *detail.Task.OwnerOrigin != owner || !detail.Task.Waiting() || BlockReason(*detail.Task.CheckoutBlock) != "host has no cgo compiler" {
		t.Fatalf("blocked task lost owner or blocker: %+v %v", detail, err)
	}
	candidates, err := assignmentReadyCandidates(ctx, s.db, time.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	free := false
	for _, c := range candidates {
		free = free || c.origin.SessionID == owner.SessionID
	}
	if !free {
		t.Fatalf("blocked task holds its owner's slot: %+v", candidates)
	}
}

func TestBlockedTaskResumesOnUserComment(t *testing.T) {
	s, task, conv := blockedFixture(t, time.Now().Add(-time.Minute))
	if _, err := s.AddTaskComment(context.Background(), "tasks", task.ID, "user", "user", "The toolchain is installed now", nil, nil); err != nil {
		t.Fatal(err)
	}
	if reason := blockReason(t, s, task.ID); reason != nil {
		t.Fatalf("user comment left blocker: %q", *reason)
	}
	assertReclaimValue(t, s, "SELECT status FROM tasks WHERE id=?", "in_progress", task.ID)
	assertEqual(t, s.db, "SELECT COUNT(*) FROM amux_thread_commands WHERE conversation_id='"+conv+"' AND kind='prompt' AND state='queued'", int64(1))
}

func TestBlockedTaskResumesWhenOwnerClears(t *testing.T) {
	s, task, conv := blockedFixture(t, time.Now().Add(-time.Minute))
	// The first clear wakes the saved session once; a repeated clear is a no-op.
	for range 2 {
		if err := s.BlockTask(context.Background(), "tasks", task.ID, *task.OwnerOrigin, ""); err != nil {
			t.Fatal(err)
		}
		if reason := blockReason(t, s, task.ID); reason != nil {
			t.Fatalf("owner clear left blocker: %q", *reason)
		}
		assertEqual(t, s.db, "SELECT COUNT(*) FROM amux_thread_commands WHERE conversation_id='"+conv+"' AND kind='prompt' AND state='queued'", int64(1))
	}
}

func TestBlockedTaskResumesOnReassignment(t *testing.T) {
	ctx := context.Background()
	now := time.UnixMilli(1_800_000_000_000)
	s, task, actor, target := reassignmentFixture(t, nil, now)
	if _, err := s.TransitionTask(ctx, "tasks", task.ID, "in_progress", &actor); err != nil {
		t.Fatal(err)
	}
	if err := s.BlockTask(ctx, "tasks", task.ID, actor, "waiting on an external system"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReassignTask(ctx, "tasks", task.ID, actor, target, now); err != nil {
		t.Fatal(err)
	}
	if reason := blockReason(t, s, task.ID); reason != nil {
		t.Fatalf("new owner inherited blocker: %q", *reason)
	}
	assertEqual(t, s.db, "SELECT COUNT(*) FROM task_checkout_blocks WHERE task_id='"+task.ID+"'", int64(0))
}

func ownerFreesSlot(t *testing.T, s *Store, owner string) bool {
	t.Helper()
	candidates, err := assignmentReadyCandidates(context.Background(), s.db, time.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range candidates {
		if c.origin.SessionID == owner {
			return true
		}
	}
	return false
}

// A checkout prerequisite recorded by the worker is not an external blocker:
// it neither frees the slot nor clears on an ordinary user comment.
func TestCheckoutBlockIsNotAnExternalBlocker(t *testing.T) {
	ctx := context.Background()
	s := taskStore(t)
	owner := assignmentOrigin(uuid.NewString(), uuid.NewString(), "codex", "linux")
	task := reminderInProgressTask(t, s, &owner, time.Now().UnixMilli())
	reportAssignmentPresence(t, s, time.Now(), "waiting", 1, idleAssignmentAgent("tasks", owner, time.Now()))
	if err := s.SetTaskCheckoutBlock(ctx, "tasks", task.ID, owner, "remote unreachable"); err != nil {
		t.Fatal(err)
	}
	if ownerFreesSlot(t, s, owner.SessionID) {
		t.Fatal("checkout prerequisite freed the owner's slot")
	}
	if _, err := s.AddTaskComment(ctx, "tasks", task.ID, "user", "user", "any news?", nil, nil); err != nil {
		t.Fatal(err)
	}
	reason := blockReason(t, s, task.ID)
	if reason == nil || *reason != "remote unreachable" || IsExternalBlock(reason) {
		t.Fatalf("checkout prerequisite changed by a user comment: %v", reason)
	}
}

// A user comment that clears a blocker follows the answered-question recovery
// window: an offline owner, or one that does not resume within it, loses the task.
func TestClearedBlockerRecoversFromOfflineOrNonresumingOwner(t *testing.T) {
	for _, online := range []bool{false, true} {
		name := "offline"
		if online {
			name = "online_not_resuming"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			s, task, _ := blockedFixture(t, time.Now().Add(-time.Minute))
			owner := *task.OwnerOrigin
			registry := reminderTestRegistry(t)
			comment, err := s.AddTaskComment(ctx, "tasks", task.ID, "user", "user", "The toolchain is installed now", nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			commentAt := time.UnixMilli(comment.CreatedAt).UTC()
			sequence := int64(0)
			tick := func(at time.Time) {
				t.Helper()
				if online {
					sequence++
					presence := idleAssignmentAgent("tasks", owner, at)
					presence.LastActivityAt = ptrI64(commentAt.Add(-time.Minute).UnixMilli())
					reportAssignmentPresence(t, s, at, "waiting", sequence, presence)
				}
				if err := s.ReconcileRouterProgress(ctx, registry, reminderClock(at)); err != nil {
					t.Fatal(err)
				}
			}
			if online {
				tick(commentAt.Add(time.Minute))
				assertReclaimValue(t, s, "SELECT status FROM tasks WHERE id=?", "in_progress", task.ID)
				detail, err := s.Task(ctx, "tasks", task.ID)
				if err != nil || detail.Task.OwnerOrigin == nil || *detail.Task.OwnerOrigin != owner {
					t.Fatalf("online owner lost the task inside the recovery window: %+v %v", detail, err)
				}
				tick(commentAt.Add(16 * time.Minute))
			} else {
				tick(commentAt.Add(time.Minute))
			}
			assertReclaimValue(t, s, "SELECT owner_origin_json FROM tasks WHERE id=?", nil, task.ID)
			assertReclaimValue(t, s, "SELECT status FROM tasks WHERE id=?", "todo", task.ID)
		})
	}
}
