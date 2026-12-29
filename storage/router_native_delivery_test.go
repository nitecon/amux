package storage

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/controllers"
	"github.com/nitecon/amux/fism"
	"github.com/nitecon/amux/worker/conversation"
	"github.com/nitecon/amux/worker/identity/agent"
)

func nativeDeliveryRegistry(t *testing.T) *fism.Registry {
	t.Helper()
	r, err := fism.NewRegistry(controllers.NotificationEventDefinitions(), []fism.ControllerDefinition{
		controllers.NativeDeliveryController(nil).Definition,
		{ID: "assignment", Subscriptions: []fism.Subscription{{Event: controllers.NotifyResultEventID, MinVersion: 1, MaxVersion: 1}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func nativeNoticePayload(t *testing.T, task *Task, mode string, reminder bool, draft bool) []byte {
	t.Helper()
	return mustJSONBytes(t, map[string]any{
		"target": task.OwnerOrigin.SessionID, "project": task.ProjectIdent, "mode": mode,
		"require_idle": true, "reminder": reminder, "heading": "Continue task",
		"instructions": "Preserve the review only boundary.",
		"event":        map[string]any{"kind": "task_commented", "task": task, "comment": map[string]any{"author": "reviewer", "content": "Please inspect this"}},
		"draft":        draft,
	})
}

func mustJSONBytes(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func emitNativeNotice(t *testing.T, s *Store, r *fism.Registry, task *Task, source, mode string, reminder bool) fism.Event {
	t.Helper()
	payload := nativeNoticePayload(t, task, mode, reminder, false)
	result, err := s.EmitRouterEvent(context.Background(), r, fism.EmitRequest{ID: controllers.NotifyEventID, Version: 1, Source: source, Payload: payload})
	if err != nil || !result.Stored {
		t.Fatalf("emit notice: %+v %v", result, err)
	}
	return result.Event
}

func reportNativeDeliveryAgent(t *testing.T, s *Store, actor *agent.Origin, sequence int64, draft bool) {
	t.Helper()
	reportNativeDeliveryAgentGeneration(t, s, actor, sequence, draft, "cccccccc-cccc-4ccc-8ccc-cccccccccccc")
}

func reportNativeDeliveryAgentGeneration(t *testing.T, s *Store, actor *agent.Origin, sequence int64, draft bool, generation string) {
	t.Helper()
	now := time.Now()
	activity := now.Add(-2 * time.Minute).UnixMilli()
	_, err := s.ReportPresenceWithPrincipal(context.Background(), PresenceReport{Source: "native:delivery-test", Sequence: sequence, Agents: []PresenceAgent{{ProjectIdent: "tasks", Origin: *actor, Generation: &generation, Busy: true, Draft: draft, LastActivityAt: &activity}}}, now, "client:delivery-test")
	if err != nil {
		t.Fatal(err)
	}
}

func TestNativeDeliveryReminderWaitsForDraftThenQueuesOnceDespiteTaskBusy(t *testing.T) {
	ctx := context.Background()
	s := taskStore(t)
	actor := taskActor()
	task := ownedInProgressTask(t, s, actor)
	conversation, err := s.CreateConversation(ctx, "tasks", task.ID, actor)
	if err != nil {
		t.Fatal(err)
	}
	task, err = readTask(ctx, s.db, "tasks", task.ID)
	if err != nil {
		t.Fatal(err)
	}
	reportNativeDeliveryAgent(t, s, actor, 1, true)
	r := nativeDeliveryRegistry(t)
	event := emitNativeNotice(t, s, r, task, "plugin:reminder", "assigned", true)
	pending, err := s.ReconcileNativeDelivery(ctx, r, event)
	if err != nil || !pending {
		t.Fatalf("drafted notice should remain pending: pending=%t err=%v", pending, err)
	}
	assertEqual(t, s.db, "SELECT COUNT(*) FROM amux_thread_commands WHERE conversation_id='"+conversation.ID+"' AND kind='prompt'", int64(0))
	reportNativeDeliveryAgent(t, s, actor, 2, false)
	pending, err = s.ReconcileNativeDelivery(ctx, r, event)
	if err != nil || pending {
		t.Fatalf("idle conversation with task-busy presence should deliver: pending=%t err=%v", pending, err)
	}
	commands, err := s.ConversationCommands(ctx, "tasks", conversation.ID, 0, 10)
	if err != nil || len(commands) != 1 {
		t.Fatalf("prompt delivery commands=%+v err=%v", commands, err)
	}
	if commands[0].ID != event.UID || commands[0].Command.Kind != "prompt" {
		t.Fatalf("command identity/kind=%+v", commands[0])
	}
	if pending, err = s.ReconcileNativeDelivery(ctx, r, event); err != nil || pending {
		t.Fatalf("replay should be terminal: pending=%t err=%v", pending, err)
	}
	commands, err = s.ConversationCommands(ctx, "tasks", conversation.ID, 0, 10)
	if err != nil || len(commands) != 1 {
		t.Fatalf("replay duplicated prompt: commands=%+v err=%v", commands, err)
	}
	var resultCount int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM router_events WHERE id=? AND correlation=?", controllers.NotifyResultEventID, event.UID).Scan(&resultCount); err != nil || resultCount != 1 {
		t.Fatalf("correlated result count=%d err=%v", resultCount, err)
	}
	var resultSource string
	if err := s.db.QueryRowContext(ctx, "SELECT source FROM router_events WHERE id=? AND correlation=?", controllers.NotifyResultEventID, event.UID).Scan(&resultSource); err != nil || resultSource != "native:delivery-test" {
		t.Fatalf("result source=%q err=%v", resultSource, err)
	}
	assertEqual(t, s.db, `SELECT COUNT(*) FROM amux_heartbeat_outbox h JOIN router_events e ON e.uid=h.uid WHERE e.id='agent.notify_result'`, int64(1))
	assertEqual(t, s.db, `SELECT COUNT(*) FROM router_deliveries d JOIN router_events e ON e.seq=d.event_seq WHERE e.id='agent.notify_result'`, int64(0))

}

func TestNativeDeliveryDoesNotRouteTaskNoticeToUnrelatedConversation(t *testing.T) {
	ctx := context.Background()
	s := taskStore(t)
	actor := taskActor()
	verificationTask := ownedInProgressTask(t, s, actor)
	verificationConversation, err := s.CreateConversation(ctx, "tasks", verificationTask.ID, actor)
	if err != nil {
		t.Fatal(err)
	}
	reportNativeDeliveryAgent(t, s, actor, 1, false)

	otherTask := *verificationTask
	otherTask.ID = uuid.NewString()
	otherTask.Title = "Unrelated task"
	r := nativeDeliveryRegistry(t)
	event := emitNativeNotice(t, s, r, &otherTask, "plugin:reminder", "recipient", false)
	pending, err := s.ReconcileNativeDelivery(ctx, r, event)
	if err != nil || !pending {
		t.Fatalf("notice without its task conversation should remain pending: pending=%t err=%v", pending, err)
	}
	commands, err := s.ConversationCommands(ctx, "tasks", verificationConversation.ID, 0, 10)
	if err != nil || len(commands) != 0 {
		t.Fatalf("unrelated verification conversation received notice: commands=%+v err=%v", commands, err)
	}
	if _, err := s.db.ExecContext(ctx, "UPDATE amux_native_delivery_receipts SET expires_at=0 WHERE notify_uid=?", event.UID); err != nil {
		t.Fatal(err)
	}
	pending, err = s.ReconcileNativeDelivery(ctx, r, event)
	if err != nil || pending {
		t.Fatalf("expired undeliverable notice should settle: pending=%t err=%v", pending, err)
	}
	assertEqual(t, s.db, "SELECT status FROM amux_native_delivery_receipts WHERE notify_uid='"+event.UID+"'", "skipped")
	assertEqual(t, s.db, "SELECT json_extract(payload,'$.reason') FROM router_events WHERE id='agent.notify_result' AND correlation='"+event.UID+"'", "no-authorized-task-conversation")
}

func TestNativeDeliveryDoesNotTargetRevokedTaskConversation(t *testing.T) {
	ctx := context.Background()
	s := taskStore(t)
	actor := taskActor()
	task := ownedInProgressTask(t, s, actor)
	thread, err := s.CreateConversation(ctx, "tasks", task.ID, actor)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, "INSERT INTO thread_revoked(conversation_id,revoked_at) VALUES(?,?)", thread.ID, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	reportNativeDeliveryAgent(t, s, actor, 1, false)
	r := nativeDeliveryRegistry(t)
	event := emitNativeNotice(t, s, r, task, "plugin:reminder", "recipient", false)
	pending, err := s.ReconcileNativeDelivery(ctx, r, event)
	if err != nil || !pending {
		t.Fatalf("notice for a revoked task thread should remain undelivered: pending=%t err=%v", pending, err)
	}
	commands, err := s.ConversationCommands(ctx, "tasks", thread.ID, 0, 10)
	if err != nil || len(commands) != 0 {
		t.Fatalf("revoked task thread received notice: commands=%+v err=%v", commands, err)
	}
}

func TestNativeDeliveryAssignmentWithoutOfferSkipsInsteadOfRetargeting(t *testing.T) {
	ctx := context.Background()
	s := taskStore(t)
	actor := taskActor()
	task := ownedInProgressTask(t, s, actor)
	reportNativeDeliveryAgent(t, s, actor, 1, false)
	r := nativeDeliveryRegistry(t)
	event := emitNativeNotice(t, s, r, task, "plugin:assignment", "assigned", false)
	pending, err := s.ReconcileNativeDelivery(ctx, r, event)
	if err != nil || pending {
		t.Fatalf("missing assignment offer should terminate as skipped: pending=%t err=%v", pending, err)
	}
	assertEqual(t, s.db, "SELECT COUNT(*) FROM amux_native_delivery_receipts WHERE notify_uid='"+event.UID+"' AND status='skipped'", int64(1))
	var resultSource string
	if err := s.db.QueryRowContext(ctx, "SELECT source FROM router_events WHERE id=? AND correlation=?", controllers.NotifyResultEventID, event.UID).Scan(&resultSource); err != nil || resultSource != "plugin:native-delivery" {
		t.Fatalf("unproven assignment result source=%q err=%v", resultSource, err)
	}
}

func TestNativeDeliveryValidUnsupportedNotificationSkipsExactlyOnce(t *testing.T) {
	ctx := context.Background()
	s := taskStore(t)
	r := nativeDeliveryRegistry(t)
	cases := []struct {
		name, target, project string
		task                  json.RawMessage
	}{
		{name: "blank target and project with empty task", target: "", project: "", task: json.RawMessage(`{}`)},
		{name: "missing task ID", target: taskActor().SessionID, project: "tasks", task: json.RawMessage(`{}`)},
		{name: "nonstring task ID", target: taskActor().SessionID, project: "tasks", task: json.RawMessage(`{"id":17}`)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			payload := mustJSONBytes(t, map[string]any{"target": tc.target, "project": tc.project, "mode": "recipient", "require_idle": true, "event": map[string]any{"kind": "task_created", "task": tc.task}})
			emitted, err := s.EmitRouterEvent(ctx, r, fism.EmitRequest{ID: controllers.NotifyEventID, Version: 1, Source: "plugin:reminder", Payload: payload})
			if err != nil || !emitted.Stored {
				t.Fatalf("valid notification emit: %+v %v", emitted, err)
			}
			for i := 0; i < 2; i++ {
				pending, err := s.ReconcileNativeDelivery(ctx, r, emitted.Event)
				if err != nil || pending {
					t.Fatalf("unsupported context must terminate: pending=%t err=%v", pending, err)
				}
			}
			assertEqual(t, s.db, "SELECT status FROM amux_native_delivery_receipts WHERE notify_uid='"+emitted.Event.UID+"'", "skipped")
			assertEqual(t, s.db, "SELECT source FROM router_events WHERE id='agent.notify_result' AND correlation='"+emitted.Event.UID+"'", "plugin:native-delivery")
			assertEqual(t, s.db, "SELECT COUNT(*) FROM router_events WHERE id='agent.notify_result' AND correlation='"+emitted.Event.UID+"'", int64(1))
			assertEqual(t, s.db, "SELECT COUNT(*) FROM amux_thread_commands WHERE kind='prompt'", int64(0))
		})
	}
}

func TestNativeDeliveryMalformedPublicNotificationStillFails(t *testing.T) {
	s := taskStore(t)
	r := nativeDeliveryRegistry(t)
	event := fism.Event{UID: uuid.NewString(), ID: controllers.NotifyEventID, Version: 1, Source: "plugin:reminder", EmittedAt: time.Now().UnixMilli(), Payload: json.RawMessage(`{"target":"","project":"","mode":"unsupported","require_idle":true,"event":{"kind":"task_created","task":{}}}`)}
	if _, err := s.ReconcileNativeDelivery(context.Background(), r, event); err == nil {
		t.Fatal("malformed public notification was silently skipped")
	}
	assertEqual(t, s.db, "SELECT COUNT(*) FROM amux_native_delivery_receipts", int64(0))
}

func TestNativeDeliveryStartupContinuityTargetsCurrentExplicitReceiver(t *testing.T) {
	ctx := context.Background()
	s := taskStore(t)
	previous := taskActor()
	task := ownedInProgressTask(t, s, previous)
	current := *previous
	current.InstanceID = "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"
	c, err := s.CreateConversation(ctx, "tasks", task.ID, previous)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ResumeConversation(ctx, "tasks", c.ID, previous.InstanceID, &current); err != nil {
		t.Fatal(err)
	}
	reportNativeDeliveryAgent(t, s, &current, 1, false)
	payload := nativeNoticePayload(t, task, "recipient", false, false)
	var notice map[string]any
	if err := json.Unmarshal(payload, &notice); err != nil {
		t.Fatal(err)
	}
	notice["target"] = current.SessionID
	notice["event"].(map[string]any)["kind"] = "task_created"
	notice["receiver"] = map[string]any{"session_id": current.SessionID, "instance_id": current.InstanceID, "provider": current.Provider, "os": current.OS, "project": "tasks"}
	notice["instructions"] = "Informational continuity only; inspect prior progress."
	r := nativeDeliveryRegistry(t)
	emitted, err := s.EmitRouterEvent(ctx, r, fism.EmitRequest{ID: controllers.NotifyEventID, Version: 1, Source: "plugin:reminder", Payload: mustJSONBytes(t, notice)})
	if err != nil || !emitted.Stored {
		t.Fatalf("emit continuity notice: %+v %v", emitted, err)
	}
	if pending, err := s.ReconcileNativeDelivery(ctx, r, emitted.Event); err != nil || pending {
		t.Fatalf("continuity notice should use explicit current receiver: pending=%t err=%v", pending, err)
	}
	commands, err := s.ConversationCommands(ctx, "tasks", c.ID, 0, 10)
	if err != nil || len(commands) != 1 {
		t.Fatalf("continuity prompt=%+v err=%v", commands, err)
	}
}

func TestNativeDeliverySkipsStartupReminderParkedBeforeDispatch(t *testing.T) {
	ctx := context.Background()
	s := taskStore(t)
	actor := taskActor()
	task := ownedInProgressTask(t, s, actor)
	conversation, err := s.CreateConversation(ctx, "tasks", task.ID, actor)
	if err != nil {
		t.Fatal(err)
	}
	reportNativeDeliveryAgent(t, s, actor, 1, true)
	var notice map[string]any
	if err := json.Unmarshal(nativeNoticePayload(t, task, "recipient", false, false), &notice); err != nil {
		t.Fatal(err)
	}
	notice["receiver"] = map[string]any{"session_id": actor.SessionID, "instance_id": actor.InstanceID, "provider": actor.Provider, "os": actor.OS, "project": "tasks"}
	notice["event"].(map[string]any)["kind"] = "task_created"
	r := nativeDeliveryRegistry(t)
	emitted, err := s.EmitRouterEvent(ctx, r, fism.EmitRequest{ID: controllers.NotifyEventID, Version: 1, Source: "plugin:reminder", Payload: mustJSONBytes(t, notice)})
	if err != nil || !emitted.Stored {
		t.Fatalf("emit %+v err=%v", emitted, err)
	}
	pending, err := s.ReconcileNativeDelivery(ctx, r, emitted.Event)
	if err != nil || !pending {
		t.Fatalf("draft pending=%v err=%v", pending, err)
	}
	action := "await human decision"
	if _, err := s.UpdateTaskWorkflow(ctx, "tasks", task.ID, TaskWorkflowUpdate{Status: "user_review", ReviewAction: &action, Policy: TaskTransitionPolicy{HumanRequest: true}}, nil); err != nil {
		t.Fatal(err)
	}
	reportNativeDeliveryAgent(t, s, actor, 2, false)
	pending, err = s.ReconcileNativeDelivery(ctx, r, emitted.Event)
	if err != nil || pending {
		t.Fatalf("settle pending=%v err=%v", pending, err)
	}
	commands, err := s.ConversationCommands(ctx, "tasks", conversation.ID, 0, 10)
	if err != nil || len(commands) != 0 {
		t.Fatalf("stale reminder queued commands=%+v err=%v", commands, err)
	}
	assertEqual(t, s.db, "SELECT status FROM amux_native_delivery_receipts WHERE notify_uid='"+emitted.Event.UID+"'", "skipped")
}

func TestNativeDeliveryAdoptionReceiptSurvivesOfferInvalidationAndExpiry(t *testing.T) {
	ctx := context.Background()
	s := taskStore(t)
	migrateTestAssignmentAdoption(t, s)
	actor := taskActor()
	task := ownedInProgressTask(t, s, actor)
	r := nativeDeliveryRegistry(t)
	uid := uuid.NewString()
	payload := nativeNoticePayload(t, task, "assigned", false, false)
	origin, _ := json.Marshal(actor)
	if _, err := s.db.ExecContext(ctx, `INSERT INTO assignment_offers(notify_uid,task_id,project,session_id,reporter_source) VALUES(?,?,?,?,NULL)`, uid, task.ID, "tasks", actor.SessionID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO amux_assignment_offer_claims(notify_uid,origin_json,claim_updated_at,reporter_principal) VALUES(?,?,?,NULL)`, uid, string(origin), task.UpdatedAt); err != nil {
		t.Fatal(err)
	}
	result, err := s.EmitRouterEvent(ctx, r, fism.EmitRequest{UID: uid, ID: controllers.NotifyEventID, Version: 1, Source: "plugin:assignment", Payload: payload})
	if err != nil || !result.Stored {
		t.Fatalf("emit assignment offer: %+v %v", result, err)
	}
	old := time.Now().Add(-10 * time.Minute).UnixMilli()
	if _, err := s.db.ExecContext(ctx, "UPDATE router_events SET emitted_at=? WHERE uid=?", old, uid); err != nil {
		t.Fatal(err)
	}
	result.Event.EmittedAt = old
	c, err := s.CreateConversation(ctx, "tasks", task.ID, actor)
	if err != nil {
		t.Fatal(err)
	}
	earlierID, promptID, runID := uuid.NewString(), uuid.NewString(), uuid.NewString()
	if _, err := s.EnqueueConversationCommand(ctx, "tasks", c.ID, earlierID, conversation.Command{Kind: "prompt", Text: "prompt accepted before adoption"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.EnqueueConversationCommand(ctx, "tasks", c.ID, promptID, conversation.Command{Kind: "prompt", Text: "atomic initial assignment prompt"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO amux_thread_runs(run_id,task_id,session_id,conversation_id,prompt_id) VALUES(?,?,?,?,?)`, runID, task.ID, actor.SessionID, c.ID, promptID); err != nil {
		t.Fatal(err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := captureNativeDeliveryAdoptionIn(ctx, tx, task, *actor, runID, c.ID, promptID); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	// A task terminal transition removes its assignment mapping and offer; the
	// captured initial prompt remains a historical accepted intent.
	if _, err := s.db.ExecContext(ctx, "UPDATE tasks SET status='done',owner_origin_json=NULL,owner_agent_id=NULL WHERE id=?", task.ID); err != nil {
		t.Fatal(err)
	}
	assertEqual(t, s.db, "SELECT COUNT(*) FROM amux_thread_runs WHERE task_id='"+task.ID+"'", int64(0))
	pending, err := s.ReconcileNativeDelivery(ctx, r, result.Event)
	if err != nil || pending {
		t.Fatalf("captured adoption should ack even after expiry/offer deletion: pending=%t err=%v", pending, err)
	}
	commands, err := s.ConversationCommands(ctx, "tasks", c.ID, 0, 10)
	if err != nil || len(commands) != 2 || commands[0].ID != earlierID || commands[1].ID != promptID {
		t.Fatalf("adoption must not enqueue a second prompt: %+v err=%v", commands, err)
	}
	assertEqual(t, s.db, "SELECT status FROM amux_native_delivery_receipts WHERE notify_uid='"+uid+"'", "completed")
	var results int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM router_events WHERE id=? AND correlation=?", controllers.NotifyResultEventID, uid).Scan(&results); err != nil || results != 1 {
		t.Fatalf("adoption result count=%d err=%v", results, err)
	}
}

func TestNativeDeliveryClockFailureRollsBack(t *testing.T) {
	ctx := context.Background()
	s := taskStore(t)
	actor := taskActor()
	task := ownedInProgressTask(t, s, actor)
	r := nativeDeliveryRegistry(t)
	event := emitNativeNotice(t, s, r, task, "plugin:reminder", "recipient", false)
	if _, err := s.db.ExecContext(ctx, "DROP TABLE amux_presence_clock"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReconcileNativeDelivery(ctx, r, event); err == nil {
		t.Fatal("missing monotonic clock must fail and retry")
	}
	var receipts int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM amux_native_delivery_receipts WHERE notify_uid=?", event.UID).Scan(&receipts); err != nil {
		t.Fatal(err)
	}
	if receipts != 0 {
		t.Fatalf("failed clock read left a receipt: %d", receipts)
	}
}

func nativeAuthorityFixture(t *testing.T, draft bool) (*Store, *Task, *Conversation, *agent.Origin, *fism.Registry) {
	t.Helper()
	s, c, actor := commandConversation(t)
	task, err := readTask(context.Background(), s.db, c.ProjectIdent, c.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	reportNativeDeliveryAgent(t, s, actor, 1, draft)
	return s, task, c, actor, nativeDeliveryRegistry(t)
}

func TestNativeDeliveryPendingReceiptSurvivesReopenAndIgnoresPayloadAuthority(t *testing.T) {
	ctx := context.Background()
	s, task, c, actor, registry := nativeAuthorityFixture(t, true)
	var payload map[string]any
	if err := json.Unmarshal(nativeNoticePayload(t, task, "recipient", false, false), &payload); err != nil {
		t.Fatal(err)
	}
	payload["source"], payload["principal"] = "forged:source", "forged:principal"
	emitted, err := s.EmitRouterEvent(ctx, registry, fism.EmitRequest{ID: controllers.NotifyEventID, Version: 1, Source: "plugin:notifier", Payload: mustJSONBytes(t, payload)})
	if err != nil {
		t.Fatal(err)
	}
	if pending, err := s.ReconcileNativeDelivery(ctx, registry, emitted.Event); err != nil || !pending {
		t.Fatalf("draft should defer the frozen receipt: %v %v", pending, err)
	}
	var seq int
	var name, path string
	if err := s.db.QueryRow("PRAGMA database_list").Scan(&seq, &name, &path); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	reportNativeDeliveryAgent(t, reopened, actor, 2, false)
	for range 2 {
		if pending, err := reopened.ReconcileNativeDelivery(ctx, registry, emitted.Event); err != nil || pending {
			t.Fatalf("resumed notification: %v %v", pending, err)
		}
	}
	assertEqual(t, reopened.db, "SELECT COUNT(*) FROM amux_thread_commands WHERE conversation_id='"+c.ID+"'", int64(1))
	assertEqual(t, reopened.db, "SELECT principal FROM amux_native_delivery_receipts WHERE notify_uid='"+emitted.Event.UID+"'", "client:delivery-test")
	assertEqual(t, reopened.db, "SELECT source FROM router_events WHERE id='agent.notify_result' AND correlation='"+emitted.Event.UID+"'", "native:delivery-test")
	assertEqual(t, reopened.db, "SELECT COUNT(*) FROM router_events WHERE id='agent.notify_result' AND correlation='"+emitted.Event.UID+"'", int64(1))
}

func TestNativeDeliveryReplacementExecutionCannotReceiveFrozenNotice(t *testing.T) {
	for _, change := range []string{"instance", "generation"} {
		t.Run(change, func(t *testing.T) {
			ctx := context.Background()
			s, task, c, actor, registry := nativeAuthorityFixture(t, true)
			event := emitNativeNotice(t, s, registry, task, "plugin:notifier", "recipient", false)
			if pending, err := s.ReconcileNativeDelivery(ctx, registry, event); err != nil || !pending {
				t.Fatalf("freeze before replacement: %v %v", pending, err)
			}
			replacement := *actor
			generation := uuid.NewString()
			if change == "instance" {
				replacement.InstanceID = uuid.NewString()
				if _, err := s.ResumeConversation(ctx, c.ProjectIdent, c.ID, actor.InstanceID, &replacement); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := s.ReportPresenceWithPrincipal(ctx, PresenceReport{Source: "native:delivery-test", Sequence: 2,
				Agents: []PresenceAgent{{ProjectIdent: c.ProjectIdent, Origin: replacement, Generation: &generation, Busy: true}}}, time.Now(), "client:delivery-test"); err != nil {
				t.Fatal(err)
			}
			if pending, err := s.ReconcileNativeDelivery(ctx, registry, event); err != nil || pending {
				t.Fatalf("known replacement should skip the old execution: %v %v", pending, err)
			}
			assertEqual(t, s.db, "SELECT COUNT(*) FROM amux_thread_commands", int64(0))
			assertEqual(t, s.db, "SELECT json_extract(payload,'$.status') FROM router_events WHERE id='agent.notify_result' AND correlation='"+event.UID+"'", "skipped")
		})
	}
}

func TestNativeDeliveryCannotReuseAuthorityAfterTrustedInternalReport(t *testing.T) {
	ctx := context.Background()
	s, task, _, actor, registry := nativeAuthorityFixture(t, true)
	event := emitNativeNotice(t, s, registry, task, "plugin:notifier", "recipient", false)
	if pending, err := s.ReconcileNativeDelivery(ctx, registry, event); err != nil || !pending {
		t.Fatalf("freeze before authority change: %v %v", pending, err)
	}
	generation := "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	if _, err := s.ReportPresence(ctx, PresenceReport{Source: "native:delivery-test", Sequence: 2,
		Agents: []PresenceAgent{{ProjectIdent: "tasks", Origin: *actor, Generation: &generation, Busy: true}}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReconcileNativeDelivery(ctx, registry, event); err != nil {
		t.Fatal(err)
	}
	assertEqual(t, s.db, "SELECT COUNT(*) FROM amux_thread_commands", int64(0))
}

func TestNativeDeliveryRawObservationCannotAuthorizeExistingConversation(t *testing.T) {
	ctx := context.Background()
	s := taskStore(t)
	actor := *taskActor()
	task := makeTask(t, s, nil)
	c, err := s.CreateConversation(ctx, task.ProjectIdent, task.ID, &actor)
	if err != nil {
		t.Fatal(err)
	}
	task, err = readTask(ctx, s.db, task.ProjectIdent, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.BindConversationSession(ctx, task.ProjectIdent, c.ID, "raw-observed-session", &actor); err != nil {
		t.Fatal(err)
	}
	body := mustJSONBytes(t, map[string]any{"principal": "client:delivery-test", "agents": []map[string]any{{
		"project": task.ProjectIdent, "session_id": actor.SessionID, "instance_id": actor.InstanceID,
		"provider": actor.Provider, "os": actor.OS, "auto_assign": true,
	}}})
	if err := s.ReconcilePresenceEvent(ctx, rawPresenceRegistry(t), rawPresenceEvent(controllers.ClientHeartbeatID, "raw:principal-spoof", 1, time.Now().UnixMilli(), string(body))); err != nil {
		t.Fatal(err)
	}
	registry := nativeDeliveryRegistry(t)
	event := emitNativeNotice(t, s, registry, task, "plugin:notifier", "recipient", false)
	if _, err := s.ReconcileNativeDelivery(ctx, registry, event); err != nil {
		t.Fatal(err)
	}
	assertEqual(t, s.db, "SELECT COUNT(*) FROM amux_thread_commands", int64(0))
}

func TestNativeDeliveryResultFailureRollsBackPromptAndKeepsFrozenReceipt(t *testing.T) {
	ctx := context.Background()
	s, task, _, actor, registry := nativeAuthorityFixture(t, true)
	event := emitNativeNotice(t, s, registry, task, "plugin:notifier", "recipient", false)
	if pending, err := s.ReconcileNativeDelivery(ctx, registry, event); err != nil || !pending {
		t.Fatalf("freeze before delivery failure: %v %v", pending, err)
	}
	reportNativeDeliveryAgent(t, s, actor, 2, false)
	if _, err := s.db.Exec(`CREATE TRIGGER reject_native_result BEFORE INSERT ON router_events
		WHEN NEW.id='agent.notify_result' BEGIN SELECT RAISE(ABORT,'injected native result failure'); END`); err != nil {
		t.Fatal(err)
	}
	sub := s.EventBus().Subscribe(8)
	defer sub.Unsubscribe()
	if _, err := s.ReconcileNativeDelivery(ctx, registry, event); err == nil {
		t.Fatal("native result failure was swallowed")
	}
	assertEqual(t, s.db, "SELECT COUNT(*) FROM amux_thread_commands", int64(0))
	assertEqual(t, s.db, "SELECT status FROM amux_native_delivery_receipts WHERE notify_uid='"+event.UID+"'", "pending")
	select {
	case event := <-sub.C:
		t.Fatalf("failed delivery announced an uncommitted effect: %+v", event)
	default:
	}
	if _, err := s.db.Exec("DROP TRIGGER reject_native_result"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if pending, err := s.ReconcileNativeDelivery(ctx, registry, event); err != nil || pending {
			t.Fatalf("delivery retry: %v %v", pending, err)
		}
	}
	assertEqual(t, s.db, "SELECT COUNT(*) FROM amux_thread_commands", int64(1))
	assertEqual(t, s.db, "SELECT COUNT(*) FROM router_events WHERE id='agent.notify_result' AND correlation='"+event.UID+"'", int64(1))
}

func TestNativeDeliveryRequiresDurableResultSubscriber(t *testing.T) {
	s, task, _, _, _ := nativeAuthorityFixture(t, false)
	registry, err := fism.NewRegistry(controllers.NotificationEventDefinitions(), []fism.ControllerDefinition{controllers.NativeDeliveryController(nil).Definition})
	if err != nil {
		t.Fatal(err)
	}
	event := emitNativeNotice(t, s, registry, task, "plugin:notifier", "recipient", false)
	if _, err := s.ReconcileNativeDelivery(context.Background(), registry, event); err == nil {
		t.Fatal("notification effect committed without a durable result")
	}
	assertEqual(t, s.db, "SELECT COUNT(*) FROM amux_thread_commands", int64(0))
	assertEqual(t, s.db, "SELECT COUNT(*) FROM amux_native_delivery_receipts", int64(0))
}

func TestNativeDeliveryExpiredUnadoptedOfferCanCompensateWithoutStartingWork(t *testing.T) {
	ctx := context.Background()
	s := taskStore(t)
	actor := taskActor()
	now := time.Now()
	activity := now.Add(-time.Minute).UnixMilli()
	if _, err := s.ReportPresenceWithPrincipal(ctx, PresenceReport{Source: "native:delivery-test", Sequence: 1,
		Agents: []PresenceAgent{{ProjectIdent: "tasks", Origin: *actor, AutoAssign: true, LastActivityAt: &activity}}}, now, "client:delivery-test"); err != nil {
		t.Fatal(err)
	}
	task := makeTask(t, s, nil)
	registry := nativeDeliveryRegistry(t)
	if err := s.ReconcileRouterAssignmentsWithRegistry(ctx, registry, fism.Event{ID: "clock.tick", Version: 1, UID: uuid.NewString(), EmittedAt: now.UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	var uid string
	if err := s.db.QueryRow("SELECT notify_uid FROM assignment_offers WHERE task_id=?", task.ID).Scan(&uid); err != nil {
		t.Fatal(err)
	}
	event, err := readRouterEventByUID(ctx, s.db, uid)
	if err != nil {
		t.Fatal(err)
	}
	if pending, err := s.ReconcileNativeDelivery(ctx, registry, event); err != nil || !pending {
		t.Fatalf("unadopted offer should wait: %v %v", pending, err)
	}
	if err := s.ReconcilePresence(ctx, now.Add(6*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if pending, err := s.ReconcileNativeDelivery(ctx, registry, event); err != nil || pending {
		t.Fatalf("expired offer should settle: %v %v", pending, err)
	}
	var resultUID string
	if err := s.db.QueryRow("SELECT uid FROM router_events WHERE id='agent.notify_result' AND correlation=?", uid).Scan(&resultUID); err != nil {
		t.Fatal(err)
	}
	result, err := readRouterEventByUID(ctx, s.db, resultUID)
	if err != nil {
		t.Fatal(err)
	}
	if result.Source != "native:delivery-test" {
		t.Fatalf("expiry lost captured source: %+v", result)
	}
	if err := s.ReconcileRouterAssignmentFeedback(ctx, result); err != nil {
		t.Fatal(err)
	}
	assertEqual(t, s.db, "SELECT status FROM tasks WHERE id='"+task.ID+"'", "todo")
	assertEqual(t, s.db, "SELECT COUNT(*) FROM amux_threads", int64(0))
	assertEqual(t, s.db, "SELECT COUNT(*) FROM amux_thread_commands", int64(0))
}

func TestNativeDeliveryFinishedTaskDropsItsUnrunNotices(t *testing.T) {
	tests := []struct {
		name   string
		reopen bool
	}{
		{name: "completed task"},
		{name: "reopened task keeps later prompts", reopen: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			s := taskStore(t)
			actor := taskActor()
			if _, err := s.db.ExecContext(ctx, "UPDATE projects SET kind='adhoc'"); err != nil {
				t.Fatal(err)
			}
			if _, err := s.RegisterTarget(ctx, "tasks", TargetRegistration{Origin: *actor, Generation: actor.InstanceID}, time.Now()); err != nil {
				t.Fatal(err)
			}
			task := ownedInProgressTask(t, s, actor)
			c, err := s.CreateConversation(ctx, "tasks", task.ID, actor)
			if err != nil {
				t.Fatal(err)
			}
			if task, err = readTask(ctx, s.db, "tasks", task.ID); err != nil {
				t.Fatal(err)
			}
			reportNativeDeliveryAgent(t, s, actor, 1, false)
			r := nativeDeliveryRegistry(t)
			notice := emitNativeNotice(t, s, r, task, "plugin:reminder", "assigned", true)
			if pending, err := s.ReconcileNativeDelivery(ctx, r, notice); err != nil || pending {
				t.Fatalf("notice delivery: pending=%t err=%v", pending, err)
			}
			typed, err := s.EnqueueConversationCommand(ctx, "tasks", c.ID, uuid.NewString(), conversation.Command{Kind: "prompt", Text: "Also update the changelog."})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.CompleteTaskWork(ctx, "tasks", task.ID, strings.Repeat("a", 40), actor); err != nil {
				t.Fatal(err)
			}
			state := "SELECT state FROM amux_thread_commands WHERE conversation_id='" + c.ID + "' AND id='"
			assertEqual(t, s.db, state+notice.UID+"'", "interrupted")
			assertEqual(t, s.db, state+typed.ID+"'", "queued")
			if !tt.reopen {
				return
			}
			reviewer := machineSession(7)
			comment, err := s.ReopenTaskWithComment(ctx, "tasks", task.ID, reviewer.SessionID, "agent", "Fix the failing tests.", nil, &reviewer)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = s.TransitionTask(ctx, "tasks", task.ID, "in_progress", actor); err != nil {
				t.Fatal(err)
			}
			adopted, err := s.AdoptWorkerAssignment(ctx, "tasks", actor)
			if err != nil || adopted == nil {
				t.Fatalf("adopt reopened task %+v: %v", adopted, err)
			}
			var queued int
			if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM amux_thread_commands WHERE conversation_id=? AND kind='prompt' AND state='queued' AND created_at>=?", c.ID, comment.CreatedAt).Scan(&queued); err != nil || queued == 0 {
				t.Errorf("prompts queued after the reopen\n Recv: %#v (%v)\n Want at least 1", queued, err)
			}
			assertEqual(t, s.db, state+notice.UID+"'", "interrupted")
		})
	}
}

func TestNativeDeliveryStartupSettlesOrphanedAdoptionPrompts(t *testing.T) {
	tests := []struct {
		name      string
		status    string
		state     string
		prompt    string
		afterDone bool
		want      string
	}{
		{name: "orphaned opening", status: "done", state: "queued", prompt: "opening", want: "interrupted"},
		{name: "orphaned continuation", status: "done", state: "queued", prompt: "continuation", want: "interrupted"},
		{name: "user prompt", status: "done", state: "queued", prompt: "user", want: "queued"},
		{name: "different task", status: "done", state: "queued", prompt: "other", want: "queued"},
		{name: "later follow-up", status: "done", state: "queued", prompt: "opening", afterDone: true, want: "queued"},
		{name: "reopened work", status: "in_progress", state: "queued", prompt: "opening", want: "queued"},
		{name: "claimed prompt", status: "done", state: "claimed", prompt: "opening", want: "claimed"},
		{name: "cancelled backlog", status: "cancelled", state: "queued", prompt: "opening", want: "queued"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			s, c, _ := commandConversation(t)
			task, err := readTask(ctx, s.db, c.ProjectIdent, c.TaskID)
			if err != nil {
				t.Fatal(err)
			}
			prompt := AssignmentPrompt(task)
			switch tt.prompt {
			case "continuation":
				prompt = "Task ID: " + task.ID + "\nTitle: Old title\n\nThis task has been reopened or resumed. Use the amux MCP task_get tool to read the current task and its latest comments, review the updates, and continue the work with your existing conversation history."
			case "user":
				prompt = "Please inspect this task's latest comments."
			case "other":
				prompt = strings.ReplaceAll(prompt, task.ID, uuid.NewString())
			}
			// Model a pre-upgrade backlog with no surviving run or receipt.
			created := int64(100)
			if tt.afterDone {
				created = 300
			}
			if _, err := s.db.ExecContext(ctx, "UPDATE tasks SET status=?,done_at=200 WHERE id=?", tt.status, task.ID); err != nil {
				t.Fatal(err)
			}
			request := mustJSONBytes(t, conversation.Command{Kind: "prompt", Text: prompt})
			if _, err := s.db.ExecContext(ctx, `INSERT INTO amux_thread_commands(conversation_id,id,sequence,kind,request_json,request_id,target_instance_id,state,created_at,updated_at) VALUES(?,'legacy',1,'prompt',?,'','',?,?,?)`, c.ID, string(request), tt.state, created, created); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				tx, err := s.db.BeginTx(ctx, nil)
				if err != nil {
					t.Fatal(err)
				}
				if err := settleTerminalTaskPrompts(ctx, tx); err != nil {
					tx.Rollback()
					t.Fatal(err)
				}
				if err := tx.Commit(); err != nil {
					t.Fatal(err)
				}
			}
			var got string
			if err := s.db.QueryRowContext(ctx, "SELECT state FROM amux_thread_commands WHERE conversation_id=? AND id='legacy'", c.ID).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Errorf("startup prompt state\n Recv: %#v\n Want %#v", got, tt.want)
			}
		})
	}
}
