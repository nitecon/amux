package storage

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/nitecon/amux/worker/conversation"
)

func workerRunFixture(t *testing.T) (*Store, *WorkerRun) {
	t.Helper()
	s := testStore(t)
	run := WorkerRun{ID: uuid.NewString(), Server: "http://127.0.0.1:7913", Project: "demo", ConversationID: uuid.NewString(), Directory: t.TempDir(), Owner: *taskActor()}
	if err := s.SaveWorkerRun(context.Background(), run); err != nil {
		t.Fatal(err)
	}
	return s, &run
}

func TestWorkerRunCommitCancellationPreservesOtherErrors(t *testing.T) {
	for _, tc := range []struct {
		name   string
		cancel bool
		change bool
		want   error
	}{
		{name: "cancelled transaction", cancel: true, want: context.Canceled},
		{name: "active transaction rolled back", want: sql.ErrTxDone},
		{name: "change error after cancellation", cancel: true, change: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, run := workerRunFixture(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			changeErr := errors.New("fixture change failed")
			err := s.mutateWorkerRun(ctx, run.ID, func(tx *sql.Tx, _ *WorkerRun) error {
				if _, err := tx.ExecContext(ctx, "UPDATE amux_thread_worker_runs SET presence_sequence=42 WHERE id=?", run.ID); err != nil {
					return err
				}
				if tc.cancel {
					cancel()
				}
				if tc.change {
					return changeErr
				}
				// Model database/sql's cancellation rollback winning the commit race.
				if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
					return err
				}
				return nil
			})
			want := tc.want
			if tc.change {
				want = changeErr
			}
			if !errors.Is(err, want) {
				t.Fatalf("mutation error = %v, want %v", err, want)
			}
			loaded, err := s.WorkerRun(t.Context(), run.ID)
			if err != nil || loaded.PresenceSequence != run.PresenceSequence {
				t.Fatalf("rolled-back run = %+v, %v", loaded, err)
			}
		})
	}
}
func TestWorkerOutboxPreservesBindingOrderingAndAcknowledgements(t *testing.T) {
	ctx := context.Background()
	s, run := workerRunFixture(t)
	ready := conversation.Event{Kind: "session_ready", SessionID: "native"}
	first, err := s.QueueWorkerEvent(ctx, run.ID, ready)
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.QueueWorkerEvent(ctx, run.ID, conversation.Event{Kind: "text_delta", SessionID: "native", Text: "offline output"})
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatal("event IDs were reused")
	}
	pending, err := s.WorkerOutbox(ctx, run.ID, 100)
	if err != nil || len(pending) != 3 || pending[0].Kind != "bind" || pending[1].ID != first || pending[2].ID != second {
		t.Fatalf("outbox %+v %v", pending, err)
	}
	if err = s.AckWorkerOutbox(ctx, run.ID, pending[2].Sequence, 0); !errors.Is(err, ErrConversationConflict) {
		t.Fatalf("out-of-order ack: %v", err)
	}
	if err = s.AckWorkerOutbox(ctx, run.ID, pending[0].Sequence, 0); err != nil {
		t.Fatal(err)
	}
	if err = s.AckWorkerOutbox(ctx, run.ID, pending[1].Sequence, 17); err != nil {
		t.Fatal(err)
	}
	loaded, err := s.WorkerRun(ctx, run.ID)
	if err != nil || loaded.NativeSessionID != "native" || loaded.EventCursor != 17 {
		t.Fatalf("durable run %+v %v", loaded, err)
	}
	if _, err = s.QueueWorkerEvent(ctx, run.ID, conversation.Event{Kind: "session_ready", SessionID: "different"}); !errors.Is(err, ErrConversationConflict) {
		t.Fatalf("silent replacement: %v", err)
	}
}
func TestWorkerCommandJournalFencesRepeatedExecution(t *testing.T) {
	ctx := context.Background()
	s, run := workerRunFixture(t)
	c := ConversationCommand{ID: uuid.NewString(), ConversationID: run.ConversationID, Revision: 12, Sequence: 1, Command: conversation.Command{Kind: "prompt", Text: "Work"}, TargetInstanceID: run.Owner.InstanceID, State: "queued"}
	if err := s.ObserveWorkerCommand(ctx, run.ID, c); err != nil {
		t.Fatal(err)
	}
	if err := s.StartWorkerCommand(ctx, run.ID, c.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.ObserveWorkerCommand(ctx, run.ID, c); err != nil {
		t.Fatal(err)
	}
	if err := s.StartWorkerCommand(ctx, run.ID, c.ID); !errors.Is(err, ErrConversationConflict) {
		t.Fatalf("command reexecuted: %v", err)
	}
	if err := s.CompleteWorkerCommand(ctx, run.ID, c.ID, "done"); err != nil {
		t.Fatal(err)
	}
	if err := s.CompleteWorkerCommand(ctx, run.ID, c.ID, "done"); err != nil {
		t.Fatal(err)
	}
	pending, err := s.WorkerOutbox(ctx, run.ID, 100)
	if err != nil || len(pending) != 1 || pending[0].Kind != "result" {
		t.Fatalf("completion outbox %+v %v", pending, err)
	}
	loaded, err := s.WorkerRun(ctx, run.ID)
	if err != nil || loaded.CommandCursor != 12 {
		t.Fatalf("command cursor %+v %v", loaded, err)
	}
}
func TestWorkerInstanceRecoveryRequiresDrainedOutbox(t *testing.T) {
	ctx := context.Background()
	s, run := workerRunFixture(t)
	if _, err := s.QueueWorkerEvent(ctx, run.ID, conversation.Event{Kind: "session_ready", SessionID: "native"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PrepareWorkerInstance(ctx, run.ID); !errors.Is(err, ErrConversationConflict) {
		t.Fatalf("rotated before old events drained: %v", err)
	}
	pending, _ := s.WorkerOutbox(ctx, run.ID, 100)
	for _, entry := range pending {
		if err := s.AckWorkerOutbox(ctx, run.ID, entry.Sequence, 0); err != nil {
			t.Fatal(err)
		}
	}
	prepared, err := s.PrepareWorkerInstance(ctx, run.ID)
	if err != nil || prepared.PendingInstanceID == "" {
		t.Fatalf("prepare %+v %v", prepared, err)
	}
	repeated, err := s.PrepareWorkerInstance(ctx, run.ID)
	if err != nil || repeated.PendingInstanceID != prepared.PendingInstanceID {
		t.Fatalf("planned instance changed %+v %v", repeated, err)
	}
	if err = s.ActivateWorkerInstance(ctx, run.ID, prepared.PendingInstanceID); err != nil {
		t.Fatal(err)
	}
	loaded, err := s.WorkerRun(ctx, run.ID)
	if err != nil || loaded.Owner.InstanceID != prepared.PendingInstanceID || loaded.PendingInstanceID != "" {
		t.Fatalf("activate %+v %v", loaded, err)
	}
}

func TestWorkerLifecycleQueuesBeforeBindingAndDuringPendingInstance(t *testing.T) {
	ctx := context.Background()
	s, run := workerRunFixture(t)
	if _, err := s.PrepareWorkerInstance(ctx, run.ID); err != nil {
		t.Fatal(err)
	}
	for _, event := range []conversation.Event{
		{Kind: "state", Status: "worker_starting"},
		{Kind: "local_error", Status: "worker_failed", Text: "startup failed"},
	} {
		if _, err := s.QueueWorkerEvent(ctx, run.ID, event); err != nil {
			t.Fatalf("queue %+v: %v", event, err)
		}
	}
	for _, event := range []conversation.Event{
		{Kind: "local_error", Text: "not lifecycle"},
		{Kind: "state", Status: "worker_starting", SessionID: "other"},
		{Kind: "session_ready", SessionID: "native"},
	} {
		if _, err := s.QueueWorkerEvent(ctx, run.ID, event); !errors.Is(err, ErrConversationConflict) {
			t.Fatalf("queue %+v: got %v", event, err)
		}
	}
	entries, err := s.WorkerOutbox(ctx, run.ID, 100)
	if err != nil || len(entries) != 2 {
		t.Fatalf("outbox = %+v, %v", entries, err)
	}
}

func TestWorkerRunLeaseRejectsDuplicateAndReleasesOnce(t *testing.T) {
	s := testStore(t)
	release, err := s.AcquireWorkerRun("run")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.AcquireWorkerRun("run"); !errors.Is(err, ErrConversationConflict) {
		t.Fatalf("duplicate engine permitted: %v", err)
	}
	release()
	next, err := s.AcquireWorkerRun("run")
	if err != nil {
		t.Fatal(err)
	}
	defer next()
	release() // Old cleanup must not release a replacement engine's lease.
	if _, err = s.AcquireWorkerRun("run"); !errors.Is(err, ErrConversationConflict) {
		t.Fatalf("old cleanup released new engine: %v", err)
	}
}
