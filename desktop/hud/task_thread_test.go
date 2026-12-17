package hud

import (
	"context"
	"net/http"
	"reflect"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	fynetest "fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
	"github.com/google/uuid"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/conversation"
	"github.com/nitecon/amux/worker/identity/agent"
)

func taskThreadButtons(root fyne.CanvasObject) []*widget.Button {
	var findScroll func(fyne.CanvasObject) *container.Scroll
	findScroll = func(obj fyne.CanvasObject) *container.Scroll {
		switch node := obj.(type) {
		case *container.Scroll:
			if node.Direction == container.ScrollHorizontalOnly {
				return node
			}
			return findScroll(node.Content)
		case *fyne.Container:
			for _, child := range node.Objects {
				if scroll := findScroll(child); scroll != nil {
					return scroll
				}
			}
		case *container.ThemeOverride:
			return findScroll(node.Content)
		}
		return nil
	}
	scroll := findScroll(root)
	if scroll == nil {
		return nil
	}
	tabs, ok := scroll.Content.(*fyne.Container)
	if !ok {
		return nil
	}
	buttons := make([]*widget.Button, 0, len(tabs.Objects))
	for _, child := range tabs.Objects {
		if button, ok := child.(*widget.Button); ok {
			buttons = append(buttons, button)
		}
	}
	return buttons
}

func buttonLabels(buttons []*widget.Button) []string {
	labels := make([]string, len(buttons))
	for i, button := range buttons {
		labels[i] = button.Text
	}
	return labels
}

func TestTaskThreadHeaderLabelsAndOrderStayPinnedOnClick(t *testing.T) {
	fixture := startEditorBrowser(t, withoutComposerNavigationStream)
	b := fixture.browser

	created := time.Date(2026, 11, 25, 21, 4, 0, 0, time.Local).UnixMilli()
	hostAlpha := "AlphaHost"
	hostBeta := "BetaHost"
	hostNewest := "ZuluHost"

	newest := storage.Conversation{
		ID:            uuid.NewString(),
		ProjectIdent:  "demo",
		TaskID:        fixture.first.ID,
		Provider:      "claude",
		Owner:         agent.Origin{SessionID: "session-newest", Provider: "claude"},
		OwnerHostname: &hostNewest,
		CreatedAt:     created,
		UpdatedAt:     created + 30_000,
	}
	tieBeta := storage.Conversation{
		ID:            uuid.NewString(),
		ProjectIdent:  "demo",
		TaskID:        fixture.first.ID,
		Provider:      "codex",
		Owner:         agent.Origin{SessionID: "session-beta", Provider: "codex"},
		OwnerHostname: &hostBeta,
		CreatedAt:     created,
		UpdatedAt:     created + 10_000,
	}
	tieAlpha := storage.Conversation{
		ID:            uuid.NewString(),
		ProjectIdent:  "demo",
		TaskID:        fixture.first.ID,
		Provider:      "antigravity",
		Owner:         agent.Origin{SessionID: "session-alpha", Provider: "antigravity"},
		OwnerHostname: &hostAlpha,
		CreatedAt:     created,
		UpdatedAt:     created + 10_000,
	}
	oldestNoHost := storage.Conversation{
		ID:           uuid.NewString(),
		ProjectIdent: "demo",
		TaskID:       fixture.first.ID,
		Provider:     "codex",
		Owner:        agent.Origin{SessionID: "session-oldest", Provider: "codex"},
		CreatedAt:    created - 60_000,
	}

	// Put them in an unsorted order and omit them from b.conversationItems to
	// simulate going directly to the Conversations tab.
	b.conversationItems = nil
	b.conversationHistory = []storage.Conversation{oldestNoHost, tieBeta, newest, tieAlpha}

	wantLabels := []string{
		conversationLabel(newest),
		conversationLabel(tieAlpha),
		conversationLabel(tieBeta),
		conversationLabel(oldestNoHost),
	}

	// Opening a non-leftmost thread must NOT snap it to the left.
	b.openStandaloneConversation(tieBeta)
	buttons := taskThreadButtons(b.standaloneChatHost.Objects[0])
	if got := buttonLabels(buttons); !reflect.DeepEqual(got, wantLabels) {
		t.Fatalf("initial task thread labels = %#v, want %#v", got, wantLabels)
	}
	if buttons[0].Importance == widget.HighImportance || buttons[2].Importance != widget.HighImportance {
		t.Fatalf("expected index 2 (%q) to be active without snapping left", buttons[2].Text)
	}

	// Clicking the rightmost thread must highlight it in place while keeping the
	// most recently updated agent pinned to the left.
	fynetest.Tap(buttons[3])
	if b.selection.ProjectConversation != oldestNoHost.ID {
		t.Fatalf("selected conversation = %q, want %q", b.selection.ProjectConversation, oldestNoHost.ID)
	}
	buttons = taskThreadButtons(b.standaloneChatHost.Objects[0])
	if got := buttonLabels(buttons); !reflect.DeepEqual(got, wantLabels) {
		t.Fatalf("after click task thread labels = %#v, want %#v", got, wantLabels)
	}
	if buttons[0].Importance == widget.HighImportance || buttons[3].Importance != widget.HighImportance {
		t.Fatalf("expected index 3 (%q) to be active without snapping left", buttons[3].Text)
	}

	// Switching tasks in Tasks view must not lose sibling threads on the active
	// task thread in Conversations view.
	b.conversationItems = []storage.Conversation{{
		ID:           uuid.NewString(),
		ProjectIdent: "demo",
		TaskID:       fixture.second.ID,
		Provider:     "claude",
		Owner:        agent.Origin{SessionID: "other-task-agent", Provider: "claude"},
		CreatedAt:    created,
	}}
	b.conversationHistory = nil
	fynetest.Tap(buttons[1])
	buttons = taskThreadButtons(b.standaloneChatHost.Objects[0])
	if got := buttonLabels(buttons); !reflect.DeepEqual(got, wantLabels) {
		t.Fatalf("after selecting another task, labels = %#v, want %#v", got, wantLabels)
	}
	if buttons[1].Importance != widget.HighImportance {
		t.Fatalf("expected index 1 (%q) to be active", buttons[1].Text)
	}
}

func TestDirectConversationsTabShowsTaskThreadNamesAndOrder(t *testing.T) {
	fixture := startEditorBrowser(t, func(next http.Handler) http.Handler {
		return withoutComposerNavigationStream(next)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	hostOne := "Defcon2"
	hostTwo := "WillsM4Max.local"
	agentOne := agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "claude", OS: "linux"}
	agentTwo := agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "codex", OS: "macos"}
	if accepted, err := fixture.store.ReportPresence(ctx, storage.PresenceReport{
		Source: "pool-1", Sequence: 1, Hostname: &hostOne,
		Agents: []storage.PresenceAgent{{ProjectIdent: "demo", Origin: agentOne}},
	}, time.Now().UTC()); err != nil || !accepted {
		t.Fatalf("presence one: accepted=%v err=%v", accepted, err)
	}
	if accepted, err := fixture.store.ReportPresence(ctx, storage.PresenceReport{
		Source: "pool-2", Sequence: 1, Hostname: &hostTwo,
		Agents: []storage.PresenceAgent{{ProjectIdent: "demo", Origin: agentTwo}},
	}, time.Now().UTC()); err != nil || !accepted {
		t.Fatalf("presence two: accepted=%v err=%v", accepted, err)
	}

	firstCreated, err := fixture.store.CreateConversation(ctx, "demo", fixture.first.ID, &agentOne)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.BindConversationSession(ctx, "demo", firstCreated.ID, "native-one", &agentOne); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.AppendConversationEvent(ctx, "demo", firstCreated.ID, uuid.NewString(),
		conversation.Event{Kind: "text_delta", SessionID: "native-one", Text: "prior contributor report"}, &agentOne); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.UpdateTaskWorkflow(ctx, "demo", fixture.first.ID, storage.TaskWorkflowUpdate{
		Status: "todo", Changeset: []byte("null"),
	}, &agentOne); err != nil {
		t.Fatal(err)
	}
	reopened, err := fixture.store.CreateConversation(ctx, "demo", fixture.first.ID, &agentTwo)
	if err != nil || reopened.ID != firstCreated.ID || reopened.Watermark < 1 {
		t.Fatalf("handoff did not keep the task thread: %+v %v", reopened, err)
	}
	b := fixture.browser
	b.conversationItems = nil
	b.taskThreadItems = nil
	b.selection.ProjectConversation = reopened.ID
	b.setMainView("Conversations")
	waitBrowser(t, fixture.callbacks, func() bool {
		chat := b.chats[chatKey("demo", reopened.ID)]
		return !b.projectConversationsLoading && chat != nil && chat.model.Sequence() >= reopened.Watermark
	})
	buttons := taskThreadButtons(b.standaloneChatHost.Objects[0])
	if len(buttons) != 1 || buttons[0].Importance != widget.HighImportance {
		t.Fatalf("task view has %d threads after handoff", len(buttons))
	}
	var found bool
	for _, item := range b.chats[chatKey("demo", reopened.ID)].Snapshot().Items {
		found = found || item.Text == "prior contributor report"
	}
	if !found {
		t.Fatal("prior agent transcript was lost during handoff")
	}
}
