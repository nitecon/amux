package storage

import (
	"testing"

	"github.com/google/uuid"
	"github.com/nitecon/amux/worker/conversation"
)

func TestConversationCommandSnapshotsCoalesceRetargetHistory(t *testing.T) {
	ctx := t.Context()
	s, thread, actor := commandConversation(t)
	var ids []string
	for _, text := range []string{"first", "second", "pending"} {
		id := uuid.NewString()
		if _, err := s.EnqueueConversationCommand(ctx, "tasks", thread.ID, id, conversation.Command{Kind: "prompt", Text: text}); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	for _, id := range ids[:2] {
		if _, err := s.ClaimConversationCommand(ctx, "tasks", thread.ID, id, actor); err != nil {
			t.Fatal(err)
		}
		if _, err := s.FinishConversationCommand(ctx, "tasks", thread.ID, id, "done", actor); err != nil {
			t.Fatal(err)
		}
	}
	// Repeated notifications still describe one pending command. A reconnect
	// must reach its newest target without replaying all these notifications.
	if _, err := s.db.ExecContext(ctx, `WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<5000)
 INSERT INTO amux_thread_command_changes(conversation_id,command_id) SELECT ?,? FROM n`, thread.ID, ids[2]); err != nil {
		t.Fatal(err)
	}
	cached, err := s.ConversationCommandSnapshots(ctx, "tasks", thread.ID, 0, 100)
	if err != nil || len(cached) != 3 {
		t.Fatalf("snapshots=%d err=%v, want three current commands", len(cached), err)
	}
	latest := cached[len(cached)-1]
	if latest.ID != ids[2] || latest.State != "queued" || latest.Command.Text != "pending" {
		t.Fatalf("latest queued intent: %+v", latest)
	}
	run := WorkerRun{ID: uuid.NewString(), Server: "http://fixture", Project: "tasks", ConversationID: thread.ID,
		Directory: t.TempDir(), Owner: *actor, NativeSessionID: "native", ThreadGeneration: 1}
	if err := s.SaveWorkerRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	if err := s.ObserveWorkerCommand(ctx, run.ID, latest); err != nil {
		t.Fatal(err)
	}
	planned, err := s.PrepareWorkerInstance(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	next := planned.Owner
	next.InstanceID = planned.PendingInstanceID
	if _, err := s.ResumeConversation(ctx, "tasks", thread.ID, actor.InstanceID, &next); err != nil {
		t.Fatal(err)
	}
	if err := s.ActivateWorkerInstance(ctx, run.ID, next.InstanceID); err != nil {
		t.Fatal(err)
	}
	var cursor int64
	var replayed []ConversationCommand
	for {
		page, err := s.ConversationCommandSnapshots(ctx, "tasks", thread.ID, cursor, 1)
		if err != nil {
			t.Fatal(err)
		}
		if len(page) == 0 {
			break
		}
		if len(replayed) >= 3 || page[0].Revision <= cursor {
			t.Fatalf("replay failed to coalesce or advance: %+v", page)
		}
		cursor = page[0].Revision
		replayed = append(replayed, page[0])
		if err := s.ObserveWorkerCommand(ctx, run.ID, page[0]); err != nil {
			t.Fatal(err)
		}
	}
	if len(replayed) != 3 || replayed[0].ID != ids[0] || replayed[1].ID != ids[1] || replayed[2].ID != ids[2] {
		t.Fatalf("latest-revision pagination: %+v", replayed)
	}
	commands, err := s.WorkerCommands(ctx, run.ID)
	if err != nil || len(commands) != 1 || commands[0].Record.ID != ids[2] || commands[0].Record.TargetInstanceID != next.InstanceID || commands[0].Record.Revision <= latest.Revision || commands[0].State != "new" {
		t.Fatalf("queued prompt did not reach the resumed worker: %+v %v", commands, err)
	}
	var historyCount int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM amux_thread_command_changes WHERE conversation_id=?", thread.ID).Scan(&historyCount); err != nil || historyCount != 5008 {
		t.Fatalf("history changed: count=%d err=%v", historyCount, err)
	}
	if _, err := s.ConversationCommandSnapshots(ctx, "wrong-project", thread.ID, 0, 1); err == nil {
		t.Fatal("snapshot reader crossed project scope")
	}
}
