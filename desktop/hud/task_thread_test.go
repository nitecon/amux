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

func TestTaskOutputRunsStayOrderedAndPinnedOnClick(t *testing.T) {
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

	// The task's runs arrive unsorted, and the user is looking at another view.
	b.conversationItems = []storage.Conversation{oldestNoHost, tieBeta, newest, tieAlpha}
	b.setMainView("Chat")

	wantLabels := []string{
		conversationLabel(newest),
		conversationLabel(tieAlpha),
		conversationLabel(tieBeta),
		conversationLabel(oldestNoHost),
	}

	// Opening a non-leftmost run must NOT snap it to the left.
	b.openTaskOutput(tieBeta)
	if b.mainView != "Tasks" || !b.taskChatPage.Visible() || b.selectedConversation != tieBeta.ID {
		t.Fatalf("task output opened in view %q, selected %q", b.mainView, b.selectedConversation)
	}
	if b.selection.ProjectConversation != "" {
		t.Fatalf("task output became the selected chat %q", b.selection.ProjectConversation)
	}
	buttons := taskThreadButtons(b.taskChatPage)
	if got := buttonLabels(buttons); !reflect.DeepEqual(got, wantLabels) {
		t.Fatalf("initial run labels\n Recv: %#v\n Want %#v", got, wantLabels)
	}
	if buttons[0].Importance == widget.HighImportance || buttons[2].Importance != widget.HighImportance {
		t.Fatalf("expected index 2 (%q) to be active without snapping left", buttons[2].Text)
	}

	// Clicking the rightmost run must highlight it in place while keeping the
	// most recently updated agent pinned to the left.
	fynetest.Tap(buttons[3])
	if b.selectedConversation != oldestNoHost.ID || b.mainView != "Tasks" {
		t.Fatalf("selected run = %q in %q, want %q in Tasks", b.selectedConversation, b.mainView, oldestNoHost.ID)
	}
	buttons = taskThreadButtons(b.taskChatPage)
	if got := buttonLabels(buttons); !reflect.DeepEqual(got, wantLabels) {
		t.Fatalf("after click run labels\n Recv: %#v\n Want %#v", got, wantLabels)
	}
	if buttons[0].Importance == widget.HighImportance || buttons[3].Importance != widget.HighImportance {
		t.Fatalf("expected index 3 (%q) to be active without snapping left", buttons[3].Text)
	}
}

func TestTaskOutputOpensWithItsTaskAndStaysOutOfChat(t *testing.T) {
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
	if b.mainView != "Chat" {
		t.Fatalf("default view = %q, want Chat", b.mainView)
	}
	b.refreshTaskDetail()
	waitBrowser(t, fixture.callbacks, func() bool { return len(b.conversationItems) == 1 })
	b.openTaskOutput(b.conversationItems[0])
	waitBrowser(t, fixture.callbacks, func() bool {
		chat := b.chats[chatKey("demo", reopened.ID)]
		return chat != nil && chat.model.Sequence() >= reopened.Watermark
	})
	if b.mainView != "Tasks" || !b.taskChatPage.Visible() || b.selectedConversation != reopened.ID {
		t.Fatalf("task output opened in view %q, selected %q", b.mainView, b.selectedConversation)
	}
	if buttons := taskThreadButtons(b.taskChatPage); len(buttons) != 0 {
		t.Fatalf("a task with one run offers %d run buttons", len(buttons))
	}
	var found bool
	for _, item := range b.chats[chatKey("demo", reopened.ID)].Snapshot().Items {
		found = found || item.Text == "prior contributor report"
	}
	if !found {
		t.Fatal("prior agent transcript was lost during handoff")
	}
	chatThread := registeredDesktopConversation(t, fixture.store, "demo")
	b.setMainView("Chat")
	waitBrowser(t, fixture.callbacks, func() bool { return !b.projectConversationsLoading && len(b.conversationHistory) > 0 })
	if len(b.conversationHistory) != 1 || b.conversationHistory[0].ID != chatThread.ID || b.conversationHistory[0].TaskID != "" {
		t.Fatalf("Chat history must list chat threads only: %+v", b.conversationHistory)
	}
	if b.selection.ProjectConversation == reopened.ID {
		t.Fatal("task output became the selected chat")
	}
	b.openStandaloneConversation(*reopened)
	if b.selection.ProjectConversation == reopened.ID {
		t.Fatal("task output opened as a chat")
	}
}

func TestTaskOutputOffersRunsFromALaterPage(t *testing.T) {
	fixture := startEditorBrowser(t, withoutComposerNavigationStream)
	b := fixture.browser
	created := time.Date(2026, 11, 25, 21, 4, 0, 0, time.Local).UnixMilli()
	run := func(session string, updated int64) storage.Conversation {
		return storage.Conversation{
			ID:           uuid.NewString(),
			ProjectIdent: "demo",
			TaskID:       fixture.first.ID,
			Provider:     "claude",
			Owner:        agent.Origin{SessionID: session, Provider: "claude"},
			CreatedAt:    created,
			UpdatedAt:    updated,
		}
	}
	shown, fetched := run("session-shown", created+30_000), run("session-fetched", created+10_000)
	b.conversationItems = []storage.Conversation{shown}
	b.openTaskOutput(shown)
	if buttons := taskThreadButtons(b.taskChatPage); len(buttons) != 0 {
		t.Fatalf("a task with one run offers %d run buttons", len(buttons))
	}

	b.conversationsMore = true
	b.applyMoreConversations("demo", fixture.first.ID, b.taskGen, []storage.Conversation{fetched}, nil)
	buttons := taskThreadButtons(b.taskChatPage)
	want := []string{conversationLabel(shown), conversationLabel(fetched)}
	if got := buttonLabels(buttons); !reflect.DeepEqual(got, want) {
		t.Fatalf("run labels after loading more\n Recv: %#v\n Want %#v", got, want)
	}
	if b.selectedConversation != shown.ID || buttons[0].Importance != widget.HighImportance {
		t.Fatalf("loading more runs changed the selected run to %q", b.selectedConversation)
	}
	fynetest.Tap(buttons[1])
	if b.selectedConversation != fetched.ID {
		t.Fatalf("selected run = %q, want the fetched run %q", b.selectedConversation, fetched.ID)
	}
}
