package storage

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/nitecon/amux/worker/conversation"
	"github.com/nitecon/amux/worker/identity/agent"
)

func TestRestartMissingTaskThreadFencesAndPreservesEvents(t *testing.T) {
	ctx := t.Context()
	s := taskStore(t)
	task := makeTask(t, s, nil)
	actor := taskActor()
	c, err := s.CreateConversation(ctx, "tasks", task.ID, actor)
	if err != nil {
		t.Fatal(err)
	}
	restart := func(native string, generation int64, owner *agent.Origin) (*Conversation, error) {
		return s.RestartMissingTaskThread(ctx, "tasks", c.ID, native, generation, owner, conversation.MissingThreadRecoveryEvent(native, owner.SessionID, generation))
	}
	if _, err = s.BindThreadSession(ctx, "tasks", c.ID, "old", c.Generation, actor, ""); err != nil {
		t.Fatal(err)
	}
	event := conversation.Event{Kind: "text_delta", SessionID: "old", Text: "history"}
	eventID := uuid.NewString()
	if _, err = s.AppendThreadEvent(ctx, "tasks", c.ID, c.Generation, eventID, event, actor); err != nil {
		t.Fatal(err)
	}
	if _, err = restart("old", c.Generation+1, actor); !errors.Is(err, ErrConversationConflict) {
		t.Fatalf("stale generation: %v", err)
	}
	other := *actor
	other.InstanceID = uuid.NewString()
	if _, err = restart("old", c.Generation, &other); !errors.Is(err, ErrTaskOwnership) {
		t.Fatalf("stale owner: %v", err)
	}
	if _, err = restart("different", c.Generation, actor); !errors.Is(err, ErrConversationConflict) {
		t.Fatalf("different native: %v", err)
	}
	for i := 0; i < 2; i++ {
		if _, err = restart("old", c.Generation, actor); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = restart("different", c.Generation, actor); !errors.Is(err, ErrConversationConflict) {
		t.Fatalf("empty binding accepted a different restart expectation: %v", err)
	}
	if _, err = s.BindThreadSession(ctx, "tasks", c.ID, "new", c.Generation, actor, ""); err != nil {
		t.Fatal(err)
	}
	if _, err = restart("old", c.Generation, actor); !errors.Is(err, ErrConversationConflict) {
		t.Fatalf("new binding replaced: %v", err)
	}
	if _, err = s.AppendThreadEvent(ctx, "tasks", c.ID, c.Generation, eventID, event, actor); err != nil {
		t.Fatalf("old committed event not idempotent: %v", err)
	}
	events, err := s.ConversationEvents(ctx, "tasks", c.ID, 0, 100)
	if err != nil || len(events) != 2 || events[0].Event.Text != "history" {
		t.Fatalf("lost history: %+v %v", events, err)
	}
}
