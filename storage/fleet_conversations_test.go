package storage

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/auth"
	"github.com/nitecon/amux/worker/conversation"
	"github.com/nitecon/amux/worker/identity/agent"
)

func registerThreadAgent(t *testing.T, s *Store, project, machine string, origin agent.Origin) (context.Context, string) {
	t.Helper()
	ctx := auth.WithEnrolledMachine(auth.WithPrincipal(t.Context(), machine), machine)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	identity, err := resolveAgent(ctx, tx, project, machine, origin, 0, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return ctx, identity.ID
}

func TestFleetConversationUsesAgentIdentityAndFencesExplicitReset(t *testing.T) {
	s := taskStore(t)
	ctx := t.Context()
	origin := *taskActor()
	const machine = "linux-host"
	ownerCtx, agentID := registerThreadAgent(t, s, "tasks", machine, origin)
	now := time.Now().UTC()
	host := "linux-node"
	if accepted, err := s.ReportPresenceWithPrincipal(ctx, PresenceReport{
		Source: "fixture-pool", Sequence: 1, Hostname: &host,
		Agents: []PresenceAgent{{ProjectIdent: "tasks", Origin: origin}},
	}, now, machine); err != nil || !accepted {
		t.Fatalf("presence accepted %v, %v", accepted, err)
	}
	opened, err := s.OpenFleetConversation(ctx, "tasks", agentID, now)
	if err != nil || opened.ID != agentID || opened.Hostname != host || opened.Owner != origin || opened.Generation != 1 {
		t.Fatalf("opened %+v, %v", opened, err)
	}
	if _, err := s.BindThreadSession(ownerCtx, "tasks", agentID, "native-thread", 1, &origin, machine); err != nil {
		t.Fatal(err)
	}
	event := conversation.Event{Kind: "text_delta", SessionID: "native-thread", Text: "retain across viewing"}
	eventID := uuid.NewString()
	recorded, err := s.AppendThreadEvent(ownerCtx, "tasks", agentID, 1, eventID, event, &origin)
	if err != nil || recorded.Author == nil || recorded.Author.AgentID != agentID || recorded.Sequence != 1 {
		t.Fatalf("recorded %+v, %v", recorded, err)
	}
	other := auth.WithEnrolledMachine(auth.WithPrincipal(ctx, "mac-host"), "mac-host")
	view, err := s.OpenFleetConversation(other, "tasks", agentID, now)
	if err != nil || view.Owner != origin || view.ID != agentID || view.Watermark != 1 {
		t.Fatalf("second host changed the chat or its owner: %+v %v", view, err)
	}
	if _, err := s.AppendThreadEvent(other, "tasks", agentID, 1, eventID, event, &origin); !errors.Is(err, ErrTaskOwnership) {
		t.Fatalf("viewer could write with copied origin: %v", err)
	}
	if chat, err := s.FleetConversations(other, "mac-host"); err != nil || len(chat) != 0 {
		t.Fatalf("viewer routes provider locally: %+v %v", chat, err)
	}
	if err := s.ResetFleetConversation(other, "tasks", agentID, "mac-host", false, 1); !errors.Is(err, ErrTaskOwnership) {
		t.Fatalf("viewer could truncate: %v", err)
	}
	if err := s.ResetFleetConversation(ownerCtx, "tasks", agentID, machine, false, 1); err != nil {
		t.Fatal(err)
	}
	reset, err := s.Conversation(ctx, "tasks", agentID)
	if err != nil || reset.ID != agentID || reset.Generation != 2 || reset.Watermark != 0 || reset.Owner.InstanceID == origin.InstanceID {
		t.Fatalf("reset state %+v %v", reset, err)
	}
	if _, err := s.AppendThreadEvent(ownerCtx, "tasks", agentID, 1, eventID, event, &origin); !errors.Is(err, ErrTaskOwnership) {
		t.Fatalf("stale execution could reappend after reset: %v", err)
	}
	if _, err := s.BindThreadSession(ownerCtx, "tasks", agentID, "new-native-thread", 2, &reset.Owner, machine); err != nil {
		t.Fatal(err)
	}
	event.SessionID = "new-native-thread"
	if _, err := s.AppendThreadEvent(ownerCtx, "tasks", agentID, 1, eventID, event, &reset.Owner); !errors.Is(err, ErrConversationConflict) {
		t.Fatalf("stale generation accepted under the new owner: %v", err)
	}
	if saved, err := s.AppendThreadEvent(ownerCtx, "tasks", agentID, 2, uuid.NewString(), event, &reset.Owner); err != nil || saved.Sequence != 1 {
		t.Fatalf("new session did not start a fresh sequence: %+v %v", saved, err)
	}
}

func TestFleetProviderRestartKeepsIdentityAndTranscript(t *testing.T) {
	s := taskStore(t)
	ctx := t.Context()
	origin := *taskActor()
	ownerCtx, id := registerThreadAgent(t, s, "tasks", "machine", origin)
	now := time.Now().UTC()
	if _, err := s.ReportPresenceWithPrincipal(ctx, PresenceReport{
		Source: "pool/1", Sequence: 1,
		Agents: []PresenceAgent{{ProjectIdent: "tasks", Origin: origin}},
	}, now, "machine"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.OpenFleetConversation(ctx, "tasks", id, now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.BindThreadSession(ownerCtx, "tasks", id, "gone-native", 1, &origin, "machine"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AppendThreadEvent(ownerCtx, "tasks", id, 1, uuid.NewString(), conversation.Event{Kind: "text_delta", SessionID: "gone-native", Text: "history"}, &origin); err != nil {
		t.Fatal(err)
	}
	expect := FleetProviderExpectation{SessionID: origin.SessionID, InstanceID: origin.InstanceID, NativeSessionID: "gone-native"}
	if err := s.RestartFleetProviderThread(ownerCtx, "tasks", id, "machine", expect); err != nil {
		t.Fatal(err)
	}
	info, err := s.Conversation(ctx, "tasks", id)
	if err != nil || info.Owner.SessionID != origin.SessionID || info.Owner.InstanceID == origin.InstanceID || info.NativeSessionID != "" || info.Generation != 1 || info.Watermark != 2 {
		t.Fatalf("provider restart changed transcript or host: %+v %v", info, err)
	}
	events, err := s.ConversationEvents(ctx, "tasks", id, 0, 10)
	want := "The previous Codex session could not be resumed, so this chat continues in a new session restored from the saved transcript."
	if err != nil || len(events) != 2 || events[0].Event.Text != "history" || events[1].Event.Kind != "local_error" || events[1].Event.Text != want {
		t.Fatalf("provider restart notice\n Recv: %+v %v\n Want %#v", events, err, want)
	}
	if err := s.RestartFleetProviderThread(ownerCtx, "tasks", id, "machine", expect); !errors.Is(err, ErrConversationConflict) {
		t.Fatalf("stale restart did not fence: %v", err)
	}
}

func TestFleetConversationStaysOpenWhileTaskAgentsWork(t *testing.T) {
	s := taskStore(t)
	ctx := t.Context()
	const machine = "linux-host"
	chat := *taskActor()
	worker := assignmentOrigin("cccccccc-cccc-4ccc-8ccc-cccccccccccc", "dddddddd-dddd-4ddd-8ddd-dddddddddddd", chat.Provider, chat.OS)
	enrolled, chatAgent := registerThreadAgent(t, s, "tasks", machine, chat)
	now := time.Now().UTC()
	tx, err := s.db.BeginTx(enrolled, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	taskAgent, err := resolveAgent(enrolled, tx, "tasks", machine, worker, 1, false)
	if err != nil || taskAgent.Chat || taskAgent.ID == chatAgent {
		t.Fatalf("task agent %+v, %v", taskAgent, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	// Both sessions report themselves assignable. Only the task agent may be.
	if accepted, err := s.ReportPresenceWithPrincipal(ctx, PresenceReport{
		Source: "fixture-pool", Sequence: 1,
		Agents: []PresenceAgent{idleAssignmentAgent("tasks", chat, now), idleAssignmentAgent("tasks", worker, now)},
	}, now, machine); err != nil || !accepted {
		t.Fatalf("presence accepted %v, %v", accepted, err)
	}
	first, second := makeTask(t, s, nil), makeTask(t, s, nil)
	opened, err := s.OpenFleetConversation(ctx, "tasks", chatAgent, now)
	if err != nil || opened.Owner != chat {
		t.Fatalf("chat before assignment %+v, %v", opened, err)
	}
	if err := s.ReconcileAssignments(ctx, now); err != nil {
		t.Fatal(err)
	}
	owners := map[string]int{}
	for _, task := range []*Task{first, second} {
		detail, err := s.Task(ctx, "tasks", task.ID)
		if err != nil {
			t.Fatal(err)
		}
		if detail.Task.OwnerOrigin != nil {
			owners[detail.Task.OwnerOrigin.SessionID]++
		}
	}
	tests := []struct {
		name string
		got  any
		want any
	}{
		{name: "open chat does not block the task agent", got: owners[worker.SessionID], want: 1},
		{name: "chat agent is never assigned", got: owners[chat.SessionID], want: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.got != tt.want {
				t.Errorf("assignments\n Recv: %#v\n Want %#v", tt.got, tt.want)
			}
		})
	}
	if reopened, err := s.OpenFleetConversation(ctx, "tasks", chatAgent, now); err != nil || reopened.ID != chatAgent {
		t.Fatalf("chat while a task runs on the machine %+v, %v", reopened, err)
	}
	if _, err := s.OpenFleetConversation(ctx, "tasks", taskAgent.ID, now); !errors.Is(err, ErrFleetAgentUnavailable) {
		t.Fatalf("task agent opened as a chat: %v", err)
	}
}
