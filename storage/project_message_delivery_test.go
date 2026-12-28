package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/nitecon/amux/fism"
	"github.com/nitecon/amux/worker/conversation"
	"github.com/nitecon/amux/worker/identity/agent"
)

func projectInboxTick(now time.Time) fism.Event {
	return fism.Event{Seq: 1, UID: uuid.NewString(), ID: "clock.tick", Version: 1, EmittedAt: now.UnixMilli()}
}

func reportProjectInboxNative(t *testing.T, s *Store, project string, origin agent.Origin, source string, sequence int64, draft bool, now time.Time) {
	t.Helper()
	_, err := s.ReportPresenceWithPrincipal(context.Background(), PresenceReport{Source: source, Sequence: sequence,
		Agents: []PresenceAgent{{ProjectIdent: project, Origin: origin, Busy: true, Draft: draft}}}, now, "api-key")
	if err != nil {
		t.Fatal(err)
	}
}

func createInboxConversation(t *testing.T, s *Store, project string, origin *agent.Origin) *Conversation {
	t.Helper()
	registerThreadAgent(t, s, project, "inbox-agent-"+origin.SessionID, *origin)
	created, err := s.CreateConversation(context.Background(), project, "", origin)
	if err != nil {
		t.Fatal(err)
	}
	return created
}

func TestReconcileProjectInboxQueuesDelegatedTargetCommentAsSourcePromptAndReplaySafe(t *testing.T) {
	ctx := context.Background()
	s, _, actor, delegated := delegationUpdatesFixture(t)
	conv := createInboxConversation(t, s, delegated.SourceTask.ProjectIdent, actor)
	initialID := uuid.NewString()
	if _, err := s.EnqueueConversationCommand(ctx, conv.ProjectIdent, conv.ID, initialID, conversation.Command{Kind: "prompt", Text: "initial provider prompt"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE amux_thread_commands SET state='claimed' WHERE conversation_id=? AND id=?`, conv.ID, initialID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddTaskComment(ctx, delegated.TargetTask.ProjectIdent, delegated.TargetTask.ID, "target-agent", "agent", "progress is ready", nil, nil); err != nil {
		t.Fatal(err)
	}
	var messageID int64
	if err := s.db.QueryRowContext(ctx, `SELECT id FROM messages WHERE project_ident=? AND subject='Delegated task comment added' AND content LIKE '%progress is ready%'`, delegated.SourceTask.ProjectIdent).Scan(&messageID); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	reportProjectInboxNative(t, s, delegated.SourceTask.ProjectIdent, *actor, "native:project-inbox", 1, false, now)
	tick := projectInboxTick(now)
	for i := 0; i < 2; i++ {
		if err := s.ReconcileProjectInbox(ctx, tick); err != nil {
			t.Fatal(err)
		}
	}
	commands, err := s.ConversationCommands(ctx, conv.ProjectIdent, conv.ID, 0, 10)
	if err != nil || len(commands) != 2 {
		t.Fatalf("commands=%+v err=%v, want initial plus one inbox prompt", commands, err)
	}
	if commands[0].Sequence != 1 || commands[1].Sequence != 2 || !strings.Contains(commands[1].Command.Text, "[amux project message]") ||
		!strings.Contains(commands[1].Command.Text, fmt.Sprintf("message_id: %d", messageID)) || !strings.Contains(commands[1].Command.Text, "Delegated task comment added") ||
		!strings.Contains(commands[1].Command.Text, "target-agent: progress is ready") {
		t.Fatalf("source inbox prompt was not queued after inflight work: %+v", commands)
	}
	unread, err := s.GetUnconfirmedProjectMessages(ctx, delegated.SourceTask.ProjectIdent, actor.SessionID)
	if err != nil || len(unread) != 0 {
		t.Fatalf("source session inbox remains unread: %+v err=%v", unread, err)
	}
	var acks int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM agent_confirmations WHERE project_ident=? AND agent_id=? AND message_id=?", delegated.SourceTask.ProjectIdent, actor.SessionID, messageID).Scan(&acks); err != nil || acks != 1 {
		t.Fatalf("source project message receipt count=%d err=%v", acks, err)
	}
}

func TestReconcileProjectInboxDefersDraftAndRequiresAuthenticatedCurrentSource(t *testing.T) {
	ctx := context.Background()
	s := taskStore(t)
	actor := taskActor()
	conversation := createInboxConversation(t, s, "tasks", actor)
	messageID := insertProjectMessageFixture(t, s, "tasks", "user", "needs attention", false)
	now := time.Now().UTC()
	reportProjectInboxNative(t, s, "tasks", *actor, "native:inbox-deferral", 1, true, now)
	tick := projectInboxTick(now)
	if err := s.ReconcileProjectInbox(ctx, tick); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM agent_confirmations WHERE message_id=?", messageID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("draft inbox message was acknowledged: %d", count)
	}
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM amux_thread_commands WHERE conversation_id=?", conversation.ID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("draft session received command count=%d err=%v", count, err)
	}
	// An in-process report may refresh presence but cannot borrow the earlier
	// network principal's sequence proof.
	if accepted, err := s.ReportPresence(ctx, PresenceReport{Source: "native:inbox-deferral", Sequence: 2, Agents: []PresenceAgent{{ProjectIdent: "tasks", Origin: *actor, Busy: true}}}, now.Add(time.Second)); err != nil || !accepted {
		t.Fatalf("trusted report accepted=%t err=%v", accepted, err)
	}
	if err := s.ReconcileProjectInbox(ctx, projectInboxTick(now.Add(time.Second))); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM agent_confirmations WHERE message_id=?", messageID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("untrusted sequence was acknowledged count=%d err=%v", count, err)
	}
	// A fresh authenticated sequence removes the draft and restores delivery.
	reportProjectInboxNative(t, s, "tasks", *actor, "native:inbox-deferral", 3, false, now.Add(2*time.Second))
	if err := s.ReconcileProjectInbox(ctx, projectInboxTick(now.Add(2*time.Second))); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM agent_confirmations WHERE message_id=?", messageID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("authenticated non-draft sequence did not confirm count=%d err=%v", count, err)
	}
}

func TestReconcileProjectInboxRollsBackCommandWhenPerAgentAckFails(t *testing.T) {
	ctx := context.Background()
	s := taskStore(t)
	actor := taskActor()
	conversation := createInboxConversation(t, s, "tasks", actor)
	messageID := insertProjectMessageFixture(t, s, "tasks", "user", "atomic delivery", false)
	now := time.Now().UTC()
	reportProjectInboxNative(t, s, "tasks", *actor, "native:inbox-rollback", 1, false, now)
	if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER fail_project_inbox_ack BEFORE INSERT ON agent_confirmations
		BEGIN SELECT RAISE(ABORT,'forced ack failure'); END`); err != nil {
		t.Fatal(err)
	}
	if err := s.ReconcileProjectInbox(ctx, projectInboxTick(now)); err == nil {
		t.Fatal("expected per-agent ack failure")
	}
	var commands, acks int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM amux_thread_commands WHERE conversation_id=?", conversation.ID).Scan(&commands); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM agent_confirmations WHERE message_id=?", messageID).Scan(&acks); err != nil {
		t.Fatal(err)
	}
	if commands != 0 || acks != 0 {
		t.Fatalf("failed atomic delivery left commands=%d acknowledgements=%d", commands, acks)
	}
	if _, err := s.db.ExecContext(ctx, "DROP TRIGGER fail_project_inbox_ack"); err != nil {
		t.Fatal(err)
	}
	if err := s.ReconcileProjectInbox(ctx, projectInboxTick(now)); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM amux_thread_commands WHERE conversation_id=?", conversation.ID).Scan(&commands); err != nil || commands != 1 {
		t.Fatalf("retry did not deliver once commands=%d err=%v", commands, err)
	}
}

func TestProjectInboxRejectsAmbiguousLiveSessionIncludingDraftInstance(t *testing.T) {
	ctx := context.Background()
	s := taskStore(t)
	actor := taskActor()
	conversation := createInboxConversation(t, s, "tasks", actor)
	messageID := insertProjectMessageFixture(t, s, "tasks", "user", "ambiguous session", false)
	now := time.Now().UTC()
	reportProjectInboxNative(t, s, "tasks", *actor, "native:inbox-ambiguous", 1, false, now)
	other := *actor
	other.InstanceID = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	_, err := s.db.ExecContext(ctx, `INSERT INTO amux_presence_agents(project_ident,instance_id,session_id,provider,os,source,sequence,seen_at,last_activity_at,busy,draft,auto_assign,review_context_clear,state,hostname,goal,generation,agent_id,report_kind,event_agent_json,identity_seq,activity_seq,binding_required,binding_remote)
		VALUES('tasks',?,?,?,?,'native:second-instance',1,?,NULL,1,1,0,0,'busy',NULL,NULL,NULL,NULL,'native',NULL,0,0,0,NULL)`, other.InstanceID, other.SessionID, other.Provider, other.OS, now.UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	recipient := projectInboxRecipient{project: "tasks", instance: actor.InstanceID, session: actor.SessionID, provider: actor.Provider, os: actor.OS, source: "native:inbox-ambiguous", sequence: 1}
	if delivered, err := s.deliverProjectInboxRecipient(ctx, recipient, now.UnixMilli(), 32); err != nil || delivered {
		t.Fatalf("ambiguous identity delivered=%t err=%v", delivered, err)
	}
	var commands, acks int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM amux_thread_commands WHERE conversation_id=?", conversation.ID).Scan(&commands); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM agent_confirmations WHERE message_id=?", messageID).Scan(&acks); err != nil || commands != 0 || acks != 0 {
		t.Fatalf("ambiguous session effects commands=%d acks=%d err=%v", commands, acks, err)
	}
	if _, err := s.db.ExecContext(ctx, "DELETE FROM amux_presence_agents WHERE project_ident='tasks' AND instance_id=?", other.InstanceID); err != nil {
		t.Fatal(err)
	}
	if reopened := createInboxConversation(t, s, "tasks", actor); reopened.ID != conversation.ID {
		t.Fatal("reopen duplicated the agent's conversation")
	}
	if err := s.ReconcileProjectInbox(ctx, projectInboxTick(now)); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM agent_confirmations WHERE message_id=?", messageID).Scan(&acks); err != nil || acks != 1 {
		t.Fatalf("canonical conversation did not acknowledge once: count=%d err=%v", acks, err)
	}
}

func TestProjectInboxPromptIsBoundedAndPreservesStoredMessage(t *testing.T) {
	message := ProjectMessage{ID: 77, ProjectIdent: "tasks", Source: "user", MessageType: "comment", SentAt: 1, Content: strings.Repeat("💡", 20_000)}
	text := renderProjectInboxPrompt(message)
	if len(text) > projectInboxPromptLimit || !utf8.ValidString(text) || !strings.Contains(text, "call project_message_thread with id 77") {
		t.Fatalf("bounded prompt bytes=%d valid=%t cue=%t", len(text), utf8.ValidString(text), strings.Contains(text, "call project_message_thread with id 77"))
	}
	if message.Content != strings.Repeat("💡", 20_000) {
		t.Fatal("rendering mutated the stored message value")
	}
}

func TestProjectInboxBacklogDrainsAcrossTicksAndFullRecipientDoesNotStarvePeer(t *testing.T) {
	t.Run("drains after queue capacity frees", func(t *testing.T) {
		ctx := context.Background()
		s := taskStore(t)
		actor := taskActor()
		conv := createInboxConversation(t, s, "tasks", actor)
		for i := 0; i < 130; i++ {
			insertProjectMessageFixture(t, s, "tasks", "user", fmt.Sprintf("backlog message %d", i), false)
		}
		now := time.Now().UTC()
		reportProjectInboxNative(t, s, "tasks", *actor, "native:inbox-backlog", 1, false, now)
		for i := 0; i < 5; i++ {
			tick := projectInboxTick(now.Add(time.Duration(i) * time.Second))
			tick.Seq = int64(i + 1)
			if err := s.ReconcileProjectInbox(ctx, tick); err != nil {
				t.Fatal(err)
			}
		}
		var queued, acknowledgements int
		if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM amux_thread_commands WHERE conversation_id=? AND state IN('queued','claimed') AND kind='prompt'", conv.ID).Scan(&queued); err != nil || queued != 128 {
			t.Fatalf("full backlog queue=%d err=%v", queued, err)
		}
		if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM agent_confirmations WHERE project_ident='tasks' AND agent_id=?", actor.SessionID).Scan(&acknowledgements); err != nil || acknowledgements != 128 {
			t.Fatalf("full backlog acknowledgements=%d err=%v", acknowledgements, err)
		}
		if _, err := s.db.ExecContext(ctx, `UPDATE amux_thread_commands SET state='completed' WHERE conversation_id=? AND sequence<=4`, conv.ID); err != nil {
			t.Fatal(err)
		}
		tick := projectInboxTick(now.Add(6 * time.Second))
		tick.Seq = 6
		if err := s.ReconcileProjectInbox(ctx, tick); err != nil {
			t.Fatal(err)
		}
		if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM agent_confirmations WHERE project_ident='tasks' AND agent_id=?", actor.SessionID).Scan(&acknowledgements); err != nil || acknowledgements != 130 {
			t.Fatalf("freed queue slots did not drain remaining messages: acknowledgements=%d err=%v", acknowledgements, err)
		}
	})

	t.Run("full recipient does not block another session", func(t *testing.T) {
		ctx := context.Background()
		s := taskStore(t)
		first, second := taskActor(), *taskActor()
		firstConv := createInboxConversation(t, s, "tasks", first)
		second.SessionID = "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
		second.InstanceID = "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"
		secondConv := createInboxConversation(t, s, "tasks", &second)
		for i := 0; i < 128; i++ {
			if _, err := s.EnqueueConversationCommand(ctx, "tasks", firstConv.ID, uuid.NewString(), conversation.Command{Kind: "prompt", Text: fmt.Sprintf("occupied %d", i)}); err != nil {
				t.Fatal(err)
			}
		}
		messageID := insertProjectMessageFixture(t, s, "tasks", "user", "available for peer", false)
		now := time.Now().UTC()
		reportProjectInboxNative(t, s, "tasks", *first, "native:inbox-full-a", 1, false, now)
		reportProjectInboxNative(t, s, "tasks", second, "native:inbox-full-b", 1, false, now)
		if err := s.ReconcileProjectInbox(ctx, projectInboxTick(now)); err != nil {
			t.Fatal(err)
		}
		var firstAcks, secondAcks, secondCommands int
		if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM agent_confirmations WHERE message_id=? AND agent_id=?", messageID, first.SessionID).Scan(&firstAcks); err != nil {
			t.Fatal(err)
		}
		if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM agent_confirmations WHERE message_id=? AND agent_id=?", messageID, second.SessionID).Scan(&secondAcks); err != nil {
			t.Fatal(err)
		}
		if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM amux_thread_commands WHERE conversation_id=?", secondConv.ID).Scan(&secondCommands); err != nil || firstAcks != 0 || secondAcks != 1 || secondCommands != 1 {
			t.Fatalf("recipient isolation firstAcks=%d secondAcks=%d secondCommands=%d err=%v", firstAcks, secondAcks, secondCommands, err)
		}
	})
}

func TestProjectInboxDoesNotInjectHistoryIntoNewConversation(t *testing.T) {
	ctx := context.Background()
	s := taskStore(t)
	actor := taskActor()
	old := insertProjectMessageFixture(t, s, "tasks", "system", "old assignment", true)
	conv := createInboxConversation(t, s, "tasks", actor)
	if _, err := s.db.ExecContext(ctx, "UPDATE messages SET event_at=? WHERE id=?", conv.CreatedAt-1, old); err != nil {
		t.Fatal(err)
	}
	fresh := insertProjectMessageFixture(t, s, "tasks", "user", "current message", false)
	now := time.Now()
	reportProjectInboxNative(t, s, "tasks", *actor, "native:live-inbox", 1, false, now)
	if err := s.ReconcileProjectInbox(ctx, projectInboxTick(now)); err != nil {
		t.Fatal(err)
	}
	commands, err := s.ConversationCommands(ctx, "tasks", conv.ID, 0, 10)
	if err != nil || len(commands) != 1 || !strings.Contains(commands[0].Command.Text, fmt.Sprintf("message_id: %d", fresh)) {
		t.Fatalf("expected only the live message, got %+v, %v", commands, err)
	}
	unread, err := s.GetUnconfirmedProjectMessages(ctx, "tasks", actor.SessionID)
	if err != nil || len(unread) != 1 || unread[0].ID != old {
		t.Fatalf("expected historical message in explicit inbox, got %+v, %v", unread, err)
	}
}

func TestProjectInboxKeepsProjectMessagesOutOfTaskThreads(t *testing.T) {
	ctx := context.Background()
	s := taskStore(t)
	actor := taskActor()
	task, err := s.InsertTask(ctx, TaskInsert{Project: "tasks", Title: "Assigned task", Reporter: "fixture"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	thread, err := s.CreateConversation(ctx, "tasks", task.ID, actor)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	reportProjectInboxNative(t, s, "tasks", *actor, "native:task-thread", 1, false, now)
	insertProjectMessageFixture(t, s, "tasks", "system", "another task was assigned", true)
	if err := s.ReconcileProjectInbox(ctx, projectInboxTick(now)); err != nil {
		t.Fatal(err)
	}
	unread, err := s.GetUnconfirmedProjectMessages(ctx, "tasks", actor.SessionID)
	if err != nil || len(unread) != 1 {
		t.Fatalf("project message must stay in the inbox, got %+v, %v", unread, err)
	}

	projectChat := createInboxConversation(t, s, "tasks", actor)
	fresh := insertProjectMessageFixture(t, s, "tasks", "user", "new project message", false)
	if err := s.ReconcileProjectInbox(ctx, projectInboxTick(time.Now())); err != nil {
		t.Fatal(err)
	}
	commands, err := s.ConversationCommands(ctx, "tasks", projectChat.ID, 0, 10)
	if err != nil || len(commands) == 0 || !strings.Contains(commands[len(commands)-1].Command.Text, fmt.Sprintf("message_id: %d", fresh)) {
		t.Fatalf("expected fresh message in the standalone project chat, got %+v, %v", commands, err)
	}
	commands, err = s.ConversationCommands(ctx, "tasks", thread.ID, 0, 10)
	if err != nil || len(commands) != 0 {
		t.Fatalf("project inbox contaminated the task thread: %+v, %v", commands, err)
	}
}

func TestProjectInboxAcknowledgementSurvivesReopenResumeAndCancel(t *testing.T) {
	ctx := context.Background()
	s := taskStore(t)
	actor := taskActor()
	conv := createInboxConversation(t, s, "tasks", actor)
	messageID := insertProjectMessageFixture(t, s, "tasks", "user", "resume this inbox prompt", false)
	now := time.Now().UTC()
	source := "native:inbox-resume"
	reportProjectInboxNative(t, s, "tasks", *actor, source, 1, false, now)
	if err := s.ReconcileProjectInbox(ctx, projectInboxTick(now)); err != nil {
		t.Fatal(err)
	}
	var databasePath string
	if err := s.db.QueryRowContext(ctx, "PRAGMA database_list").Scan(new(int), new(string), &databasePath); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := Open(ctx, filepath.Clean(databasePath))
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	next := *actor
	next.InstanceID = uuid.NewString()
	if _, err := reopened.ResumeConversation(ctx, "tasks", conv.ID, actor.InstanceID, &next); err != nil {
		t.Fatal(err)
	}
	now = time.Now().UTC()
	reportProjectInboxNative(t, reopened, "tasks", next, source, 2, false, now)
	if err := reopened.ReconcileProjectInbox(ctx, projectInboxTick(now)); err != nil {
		t.Fatal(err)
	}
	commands, err := reopened.ConversationCommands(ctx, "tasks", conv.ID, 0, 10)
	if err != nil || len(commands) != 1 {
		t.Fatalf("resume/reconcile commands=%+v err=%v, want the original inbox prompt only", commands, err)
	}
	wantCommandID := projectInboxCommandID("tasks", actor.SessionID, messageID)
	if commands[0].ID != wantCommandID || commands[0].TargetInstanceID != next.InstanceID || commands[0].State != "queued" {
		t.Fatalf("resumed inbox command=%+v, want stable ID queued for new instance %q", commands[0], next.InstanceID)
	}
	if _, err := reopened.ClaimConversationCommand(ctx, "tasks", conv.ID, commands[0].ID, &next); err != nil {
		t.Fatalf("claim resumed inbox prompt: %v", err)
	}
	if _, err := reopened.EnqueueConversationCommand(ctx, "tasks", conv.ID, uuid.NewString(), conversation.Command{
		Kind: "cancel", PromptCommandID: commands[0].ID,
	}); err != nil {
		t.Fatalf("enqueue cancel for claimed inbox prompt: %v", err)
	}
	if err := reopened.ReconcileProjectInbox(ctx, projectInboxTick(now.Add(time.Second))); err != nil {
		t.Fatal(err)
	}
	commands, err = reopened.ConversationCommands(ctx, "tasks", conv.ID, 0, 10)
	if err != nil || len(commands) != 2 || commands[0].ID != wantCommandID || commands[1].Command.Kind != "cancel" {
		t.Fatalf("cancel/reconcile commands=%+v err=%v, want one inbox prompt and its cancel", commands, err)
	}
	var acknowledgements int
	if err := reopened.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM agent_confirmations
		WHERE project_ident='tasks' AND agent_id=? AND message_id=?`, actor.SessionID, messageID).Scan(&acknowledgements); err != nil || acknowledgements != 1 {
		t.Fatalf("inbox acknowledgement after reopen/resume/cancel=%d err=%v", acknowledgements, err)
	}
}

func TestProjectInboxRecipientSnapshotRejectsClockAdvancedPastTTL(t *testing.T) {
	ctx := context.Background()
	s := taskStore(t)
	actor := taskActor()
	conv := createInboxConversation(t, s, "tasks", actor)
	messageID := insertProjectMessageFixture(t, s, "tasks", "user", "stale receiver", false)
	base := time.Now().UTC()
	reportProjectInboxNative(t, s, "tasks", *actor, "native:inbox-clock-advance", 1, false, base)
	recipients, err := s.projectInboxRecipients(ctx, base.UnixMilli())
	if err != nil || len(recipients) != 1 {
		t.Fatalf("initial recipient snapshot=%+v err=%v", recipients, err)
	}
	advancedClock := base.Add(time.Duration(presenceGoneAfter) * time.Millisecond).UnixMilli()
	if _, err := s.db.ExecContext(ctx, "UPDATE amux_presence_clock SET observed_at=MAX(observed_at,?) WHERE id=1", advancedClock); err != nil {
		t.Fatal(err)
	}
	if delivered, err := s.deliverProjectInboxRecipient(ctx, recipients[0], base.UnixMilli(), 32); err != nil || delivered {
		t.Fatalf("recipient expired after its snapshot: delivered=%t err=%v", delivered, err)
	}
	assertProjectInboxNoCommandOrAck(t, s, conv.ID, messageID)
}

func TestProjectInboxRecipientSnapshotRejectsProviderOSOrGenerationReplacement(t *testing.T) {
	for _, tc := range []struct {
		name  string
		field string
		value string
	}{
		{name: "provider", field: "provider", value: "claude"},
		{name: "OS", field: "os", value: "windows"},
		{name: "generation", field: "generation", value: "cccccccc-cccc-4ccc-8ccc-cccccccccccc"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			s := taskStore(t)
			actor := taskActor()
			conv := createInboxConversation(t, s, "tasks", actor)
			messageID := insertProjectMessageFixture(t, s, "tasks", "user", "binding replacement", false)
			base := time.Now().UTC()
			reportProjectInboxNative(t, s, "tasks", *actor, "native:inbox-replacement", 1, false, base)
			recipients, err := s.projectInboxRecipients(ctx, base.UnixMilli())
			if err != nil || len(recipients) != 1 {
				t.Fatalf("initial recipient snapshot=%+v err=%v", recipients, err)
			}
			query := "UPDATE amux_presence_agents SET " + tc.field + "=? WHERE project_ident='tasks' AND instance_id=? AND session_id=?"
			if _, err := s.db.ExecContext(ctx, query, tc.value, actor.InstanceID, actor.SessionID); err != nil {
				t.Fatal(err)
			}
			if delivered, err := s.deliverProjectInboxRecipient(ctx, recipients[0], base.UnixMilli(), 32); err != nil || delivered {
				t.Fatalf("replaced %s recipient: delivered=%t err=%v", tc.field, delivered, err)
			}
			assertProjectInboxNoCommandOrAck(t, s, conv.ID, messageID)
		})
	}
}

func TestProjectInboxRecipientSnapshotRejectsInstanceAddedBeforeTransaction(t *testing.T) {
	ctx := context.Background()
	s := taskStore(t)
	actor := taskActor()
	conv := createInboxConversation(t, s, "tasks", actor)
	messageID := insertProjectMessageFixture(t, s, "tasks", "user", "new instance before delivery", false)
	now := time.Now().UTC()
	reportProjectInboxNative(t, s, "tasks", *actor, "native:inbox-instance-race", 1, false, now)
	recipients, err := s.projectInboxRecipients(ctx, now.UnixMilli())
	if err != nil || len(recipients) != 1 {
		t.Fatalf("initial recipient snapshot=%+v err=%v", recipients, err)
	}
	secondInstance := uuid.NewString()
	if _, err := s.db.ExecContext(ctx, `INSERT INTO amux_presence_agents(project_ident,instance_id,session_id,provider,os,source,sequence,seen_at,last_activity_at,busy,draft,auto_assign,review_context_clear,state,hostname,goal,generation,agent_id,report_kind,event_agent_json,identity_seq,activity_seq,binding_required,binding_remote)
		VALUES('tasks',?,?,?,?,'native:inbox-instance-race-second',1,?,NULL,1,0,0,0,'busy',NULL,NULL,NULL,NULL,'native',NULL,0,0,0,NULL)`, secondInstance, actor.SessionID, actor.Provider, actor.OS, now.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if delivered, err := s.deliverProjectInboxRecipient(ctx, recipients[0], now.UnixMilli(), 32); err != nil || delivered {
		t.Fatalf("stale recipient snapshot delivered=%t err=%v", delivered, err)
	}
	assertProjectInboxNoCommandOrAck(t, s, conv.ID, messageID)
}

func assertProjectInboxNoCommandOrAck(t *testing.T, s *Store, conversationID string, messageID int64) {
	t.Helper()
	var commands, acknowledgements int
	if err := s.db.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM amux_thread_commands WHERE conversation_id=?", conversationID).Scan(&commands); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM agent_confirmations WHERE message_id=?", messageID).Scan(&acknowledgements); err != nil {
		t.Fatal(err)
	}
	if commands != 0 || acknowledgements != 0 {
		t.Fatalf("stale recipient effects: commands=%d acknowledgements=%d", commands, acknowledgements)
	}
}

func TestProjectInboxRecipientsMatchOwnerMessageTimeAndConfirmation(t *testing.T) {
	ctx := context.Background()
	s := taskStore(t)
	actor := taskActor()
	now := time.Now().UTC()
	base := now.UnixMilli() - 10000
	reportProjectInboxNative(t, s, "tasks", *actor, "native:query-fences", 1, false, now)
	addThread := func(owner agent.Origin, created int64) string {
		t.Helper()
		id := uuid.NewString()
		encoded, err := json.Marshal(owner)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = s.db.ExecContext(ctx, `INSERT INTO amux_threads(id,project_ident,provider,owner_json,created_at) VALUES(?,?,?,?,?)`, id, "tasks", owner.Provider, string(encoded), created); err != nil {
			t.Fatal(err)
		}
		return id
	}
	other := *actor
	other.InstanceID = uuid.NewString()
	addThread(other, base)
	id := insertProjectMessageFixture(t, s, "tasks", "user", "fixture", false)
	if _, err := s.db.ExecContext(ctx, `UPDATE messages SET sent_at=?,event_at=? WHERE id=?`, base+5000, base+1500, id); err != nil {
		t.Fatal(err)
	}
	expect := func(want int) {
		t.Helper()
		rows, err := s.projectInboxRecipients(ctx, now.UnixMilli())
		if err != nil || len(rows) != want {
			t.Fatalf("recipients=%+v err=%v want %d", rows, err, want)
		}
	}
	// Same session with another instance cannot authorize this recipient.
	expect(0)
	oldest := addThread(*actor, base+1000)
	addThread(*actor, base+3000)
	// A message after either matching conversation is eligible; a newer
	// matching conversation must not hide the earlier one.
	expect(1)
	if _, err := s.db.ExecContext(ctx, `INSERT INTO agent_confirmations(agent_id,project_ident,message_id,confirmed_at) VALUES(?,?,?,?)`, actor.SessionID, "tasks", id, base+6000); err != nil {
		t.Fatal(err)
	}
	expect(0)
	if _, err := s.db.ExecContext(ctx, `DELETE FROM agent_confirmations WHERE agent_id=? AND project_ident=? AND message_id=?`, actor.SessionID, "tasks", id); err != nil {
		t.Fatal(err)
	}
	// event_at wins over the newer sent_at; the boundary itself is inclusive.
	if _, err := s.db.ExecContext(ctx, `UPDATE messages SET event_at=? WHERE id=?`, base+999, id); err != nil {
		t.Fatal(err)
	}
	expect(0)
	if _, err := s.db.ExecContext(ctx, `UPDATE messages SET event_at=? WHERE id=?`, base+1000, id); err != nil {
		t.Fatal(err)
	}
	expect(1)
	if _, err := s.db.ExecContext(ctx, `DELETE FROM amux_threads WHERE id=?`, oldest); err != nil {
		t.Fatal(err)
	}
	expect(0)
}

func BenchmarkProjectInboxRecipientsWithoutMatchingConversation(b *testing.B) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(b.TempDir(), "inbox.sqlite"))
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()
	if err := s.InsertProject(ctx, Project{Ident: "fixture", ChannelName: "fixture", Kind: "adhoc"}); err != nil {
		b.Fatal(err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		b.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO amux_presence_agents(project_ident,instance_id,session_id,provider,os,source,sequence,seen_at,busy,draft,auto_assign,state) VALUES('fixture','live-instance','live-session','codex','linux','bench',1,100,0,0,1,'idle')`); err != nil {
		b.Fatal(err)
	}
	for i := 0; i < 1000; i++ {
		id := fmt.Sprintf("thread-%d", i)
		if _, err := tx.ExecContext(ctx, `INSERT INTO amux_threads(id,project_ident,provider,owner_json,created_at) VALUES(?,'fixture','codex',?,0)`, id, `{"session_id":"another-session","instance_id":"another-instance"}`); err != nil {
			b.Fatal(err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO messages(project_ident,source,content,sent_at) VALUES('fixture','user','fixture',100)`); err != nil {
			b.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rows, err := s.projectInboxRecipients(ctx, 100)
		if err != nil || len(rows) != 0 {
			b.Fatalf("recipients=%d err=%v", len(rows), err)
		}
	}
}
