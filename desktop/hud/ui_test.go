package hud

import (
	"context"
	"encoding/json"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	fynetest "fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/nitecon/amux/desktop/chat"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/conversation"
	"github.com/nitecon/amux/worker/identity/agent"
)

const (
	testProject = "demo"
	testTask    = "task-1"
	testConv    = "conversation-1"
	testSession = "native-session-1"
)

type receivedCommand struct {
	ID      string               `json:"id"`
	Command conversation.Command `json:"command"`
}

type fakeGateway struct {
	t             *testing.T
	server        *httptest.Server
	mu            sync.Mutex
	commands      []receivedCommand
	firstPromptID string
	firstPrompt   bool
	// events is the stored transcript; pages and streamAfter record how a view read it.
	events      []storage.ConversationEvent
	pages       []string
	streamAfter []string
}

type uiCallbacks struct{ pending chan func() }

func activeTaskListLoading(b *Browser) bool {
	state := b.taskLists[b.activeWorkspaceID]
	return state != nil && state.loading
}

func newUICallbacks() *uiCallbacks { return &uiCallbacks{pending: make(chan func(), 256)} }

func (q *uiCallbacks) dispatch(fn func()) { q.pending <- fn }

func (q *uiCallbacks) pump() {
	for {
		select {
		case fn := <-q.pending:
			fn()
		default:
			return
		}
	}
}

func (q *uiCallbacks) wait(timeout time.Duration, condition func() bool) bool {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	// Some conditions also check an HTTP fixture's state outside the UI queue.
	poll := time.NewTicker(5 * time.Millisecond)
	defer poll.Stop()
	for {
		q.pump()
		if condition() {
			q.pump()
			return true
		}
		select {
		case fn := <-q.pending:
			fn()
		case <-poll.C:
		case <-deadline.C:
			q.pump()
			return condition()
		}
	}
}

func newFakeGateway(t *testing.T) *fakeGateway {
	t.Helper()
	g := &fakeGateway{t: t}
	g.server = httptest.NewServer(http.HandlerFunc(g.handle))
	t.Cleanup(g.server.Close)
	return g
}

func (g *fakeGateway) handle(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	switch {
	case path == "/v1/projects/"+testProject+"/conversations/"+testConv:
		_ = json.NewEncoder(w).Encode(storage.Conversation{ID: testConv, ProjectIdent: testProject, TaskID: testTask, Watermark: int64(len(g.events))})
	case path == "/v1/projects/"+testProject+"/conversations/"+testConv+"/events":
		before, _ := strconv.Atoi(r.URL.Query().Get("before"))
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		if before < 1 || before > len(g.events)+1 || limit < 1 {
			http.Error(w, "transcripts are read from the tail", http.StatusBadRequest)
			return
		}
		g.mu.Lock()
		g.pages = append(g.pages, r.URL.RawQuery)
		g.mu.Unlock()
		_ = json.NewEncoder(w).Encode(g.events[max(0, before-1-limit) : before-1])
	case path == "/v1/projects/"+testProject+"/tasks/"+testTask:
		_ = json.NewEncoder(w).Encode(storage.Task{ID: testTask, ProjectIdent: testProject, Title: "Desktop chat task"})
	case path == "/v1/projects/"+testProject+"/conversations/"+testConv+"/stream":
		g.stream(w, r)
	case path == "/v1/projects/"+testProject+"/conversations/"+testConv+"/commands":
		var command receivedCommand
		if err := json.NewDecoder(r.Body).Decode(&command); err != nil {
			http.Error(w, "bad command", http.StatusBadRequest)
			return
		}
		g.mu.Lock()
		g.commands = append(g.commands, command)
		if command.Command.Kind == "prompt" && !g.firstPrompt {
			g.firstPrompt = true
			g.firstPromptID = command.ID
			g.mu.Unlock()
			w.WriteHeader(http.StatusServiceUnavailable) // Simulate a lost ACK after server acceptance.
			return
		}
		g.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	default:
		http.NotFound(w, r)
	}
}

func (g *fakeGateway) stream(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	g.mu.Lock()
	g.streamAfter = append(g.streamAfter, r.URL.Query().Get("after"))
	g.mu.Unlock()
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer conn.CloseNow()
	owner := agent.Origin{SessionID: "session-owner", InstanceID: "instance-owner", Provider: "codex", OS: "darwin"}
	if err = wsjson.Write(ctx, conn, gatewayclient.Frame{Type: "ready", Version: 1, ConversationID: testConv, Owner: &owner}); err != nil {
		return
	}
	for {
		if _, _, err = conn.Read(ctx); err != nil {
			return
		}
	}
}

func newFixtureModel(t *testing.T) *chat.Model {
	t.Helper()
	model := chat.New()
	events := []conversation.Event{
		{Kind: "user_message", SessionID: testSession, MessageID: "user-1", Text: "Find the config file"},
		{Kind: "tool_call", SessionID: testSession, ToolCallID: "tool-1", Title: "Bash", Data: json.RawMessage(`{"content":[{"type":"tool_use","id":"tool-1","input":{"command":"rg --files --glob '*.go' --glob '!**/vendor/**' --glob '!**/testdata/**' --hidden --no-ignore path-at-end"}}]}`)},
		{Kind: "permission", SessionID: testSession, RequestID: "request-1", ToolCallID: "tool-1", Title: "Run the search?", Data: json.RawMessage(`{"command":"rg --files","directory":"/repo"}`), Options: []conversation.PermissionOption{{ID: "allow", Name: "Allow once"}, {ID: "deny", Name: "Deny"}}},
		{Kind: "text_delta", SessionID: testSession, MessageID: "assistant-1", Text: "I will inspect the repository."},
		{Kind: "state", SessionID: testSession, Status: "message_stop"},
		{Kind: "tool_update", SessionID: testSession, ToolCallID: "tool-1", Status: "completed", Data: json.RawMessage(`"found-config.go\nfound-settings.go"`)},
	}
	for i, event := range events {
		if err := model.Apply(storage.ConversationEvent{ID: "event-" + string(rune('1'+i)), ConversationID: testConv, Sequence: int64(i + 1), Event: event}); err != nil {
			t.Fatalf("apply fixture event %d: %v", i+1, err)
		}
	}
	return model
}

func TestChatUIRendersAndSendsCommands(t *testing.T) {
	fynetest.NewApp().Settings().SetTheme(WorkspaceTheme())
	gateway := newFakeGateway(t)
	client, err := gatewayclient.New(gateway.server.URL, "test-key", gateway.server.Client())
	if err != nil {
		t.Fatal(err)
	}
	callbacks := newUICallbacks()
	ui, err := New(Config{Client: client, Project: testProject, ConversationID: testConv, Model: newFixtureModel(t), Dispatch: callbacks.dispatch})
	if err != nil {
		t.Fatal(err)
	}
	ui.commandRetryDelay = 10 * time.Millisecond
	window := fynetest.NewWindow(ui.Content())
	window.Resize(fyne.NewSize(1040, 760))
	defer func() {
		ui.Close()
		ui.Wait()
		callbacks.pump()
		window.Close()
	}()

	markup := fynetest.RenderToMarkup(window.Canvas())
	if !strings.Contains(markup, "Inspect") || !strings.Contains(markup, "rg --files") ||
		strings.Contains(markup, "path-at-end") || strings.Contains(markup, "found-config.go") ||
		strings.Contains(markup, "message_stop") {
		t.Fatalf("tool details should start collapsed; markup: %s", markup)
	}
	if !strings.Contains(markup, "Run the search?") || !strings.Contains(markup, "Allow once") || !strings.Contains(markup, "Find the config file") || !strings.Contains(markup, "Inspect request details") || strings.Contains(markup, `"directory": "/repo"`) {
		t.Fatalf("transcript or permission controls missing: %s", markup)
	}
	if err := writeHUDPNG(window.Canvas(), filepath.Join(t.TempDir(), "amux-desktop-preview.png")); err != nil {
		t.Fatalf("write visual preview: %v", err)
	}
	captureHUDState(t, "tool-collapsed", window.Canvas())

	fynetest.Tap(ui.toolButtons["tool-1"])
	callbacks.pump()
	if expanded := fynetest.RenderToMarkup(window.Canvas()); !strings.Contains(expanded, "path-at-end") || !strings.Contains(expanded, "found-config.go") {
		t.Fatal("expanded tool call does not show its details")
	}
	captureHUDState(t, "tool-expanded", window.Canvas())
	fynetest.Tap(ui.permissionDetailButtons["event-3"])
	callbacks.pump()
	if expanded := fynetest.RenderToMarkup(window.Canvas()); !strings.Contains(expanded, `"directory": "/repo"`) {
		t.Fatal("permission request details were not inspectable")
	}

	ui.Start(context.Background())
	waitForUI(t, callbacks, 3*time.Second, func() bool { return ui.heading.Text == "Desktop chat task · conversa" })
	ui.composer.SetText(" ")
	ui.composer.TypedKey(&fyne.KeyEvent{Name: fyne.KeyReturn})
	ui.composer.typedKey(&fyne.KeyEvent{Name: fyne.KeyEnter}, fyne.KeyModifierShift)
	if ui.Snapshot().Draft != "\n " {
		t.Fatalf("Shift+Enter did not insert a newline: %q", ui.Snapshot().Draft)
	}
	ui.composer.SetText("  Please inspect the task  ")
	ui.composer.TypedKey(&fyne.KeyEvent{Name: fyne.KeyReturn})
	waitForUI(t, callbacks, 4*time.Second, func() bool {
		gateway.mu.Lock()
		defer gateway.mu.Unlock()
		ui.mu.Lock()
		pending := ui.pendingPrompt != ""
		ui.mu.Unlock()
		return len(gateway.commands) >= 2 && !pending && ui.Snapshot().Draft == ""
	})
	ui.mu.Lock()
	if ui.activePrompt != "" {
		t.Fatalf("enqueue acknowledgement must not mark a prompt active: %q", ui.activePrompt)
	}
	ui.mu.Unlock()
	gateway.mu.Lock()
	if gateway.commands[0].ID == "" || gateway.commands[0].ID != gateway.commands[1].ID {
		t.Fatalf("lost-ack retry changed command ID: %#v", gateway.commands[:2])
	}
	if gateway.commands[0].Command.Text != "Please inspect the task" || ui.Snapshot().Draft != "" {
		t.Fatalf("accepted prompt should clear only its unchanged draft")
	}
	gateway.mu.Unlock()

	fynetest.Tap(ui.permissionButtons["event-3/allow"])
	waitForUI(t, callbacks, 3*time.Second, func() bool {
		gateway.mu.Lock()
		defer gateway.mu.Unlock()
		return len(gateway.commands) >= 3
	})
	gateway.mu.Lock()
	permission := gateway.commands[2]
	gateway.mu.Unlock()
	if permission.Command.Kind != "permission" || permission.Command.PermissionEventID != "event-3" || permission.Command.OptionID != "allow" {
		t.Fatalf("permission callback sent wrong intent: %#v", permission)
	}
}

func TestOwnerAndCommandFramesKeepOnlyClaimedPromptActive(t *testing.T) {
	fynetest.NewApp()
	client, err := gatewayclient.New("http://localhost", "test-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	callbacks := newUICallbacks()
	ui, err := New(Config{Client: client, Project: testProject, ConversationID: testConv, Model: newFixtureModel(t), Dispatch: callbacks.dispatch})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		ui.Close()
		ui.Wait()
		callbacks.pump()
	}()
	ui.mu.Lock()
	ui.cursor = gatewayclient.Cursor{Events: 4, Commands: 7}
	ui.activePrompt = "claimed-1"
	ui.mu.Unlock()
	if err := ui.consume(gatewayclient.Frame{Type: "command", Command: &storage.ConversationCommand{Revision: 8, ID: "queued-2", Command: conversation.Command{Kind: "prompt"}, State: "queued"}}); err != nil {
		t.Fatal(err)
	}
	callbacks.pump()
	ui.mu.Lock()
	active := ui.activePrompt
	ui.mu.Unlock()
	if active != "claimed-1" {
		t.Fatalf("queued prompt replaced active prompt: %q", active)
	}
	if err := ui.consume(gatewayclient.Frame{Type: "command", Command: &storage.ConversationCommand{Revision: 9, ID: "claimed-2", Command: conversation.Command{Kind: "prompt"}, State: "claimed"}}); err != nil {
		t.Fatal(err)
	}
	callbacks.pump()
	ui.mu.Lock()
	active = ui.activePrompt
	ui.mu.Unlock()
	if active != "claimed-1" {
		t.Fatalf("later claimed prompt replaced the current prompt: %q", active)
	}
	sequence := ui.Snapshot().Sequence
	if err := ui.consume(gatewayclient.Frame{Type: "owner"}); err != nil {
		t.Fatal(err)
	}
	callbacks.pump()
	if snapshot := ui.Snapshot(); len(snapshot.Permissions) != 0 || snapshot.Sequence != sequence {
		t.Fatalf("owner frame should clear ephemeral approvals without advancing history: %#v", snapshot)
	}
	ui.mu.Lock()
	active, cursor := ui.activePrompt, ui.cursor
	ui.mu.Unlock()
	if active != "" || cursor.Events != 4 || cursor.Commands != 9 {
		t.Fatalf("owner frame should clear cancel target without changing durable event cursor: active=%q cursor=%#v", active, cursor)
	}
}

func TestWorkerLifecycleRetiresPromptAndPermissionsButProviderRetryDoesNot(t *testing.T) {
	fynetest.NewApp()
	for _, terminal := range []conversation.Event{
		{Kind: "local_error", Status: "worker_failed", Text: "checkout failed"},
		{Kind: "state", Status: "worker_stopped", Text: "worker stopped"},
	} {
		t.Run(terminal.Status, func(t *testing.T) {
			client, err := gatewayclient.New("http://localhost", "test-key", nil)
			if err != nil {
				t.Fatal(err)
			}
			callbacks := newUICallbacks()
			model := newFixtureModel(t)
			ui, err := New(Config{Client: client, Project: testProject, ConversationID: testConv, Model: model, Dispatch: callbacks.dispatch})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { ui.Close(); ui.Wait(); callbacks.pump() }()
			ui.mu.Lock()
			ui.activePrompt = "prompt"
			ui.mu.Unlock()
			seq := model.Sequence()
			retry := storage.ConversationEvent{ID: "provider-retry", ConversationID: testConv, Sequence: seq + 1, Event: conversation.Event{Kind: "local_error", SessionID: testSession, Status: "retrying", Text: "provider retrying"}}
			if err := ui.consume(gatewayclient.Frame{Type: "event", Event: &retry}); err != nil {
				t.Fatal(err)
			}
			ui.mu.Lock()
			active := ui.activePrompt
			ui.mu.Unlock()
			if active != "prompt" || len(model.Snapshot().Permissions) != 1 {
				t.Fatal("provider retry retired active work")
			}
			event := storage.ConversationEvent{ID: "worker-terminal", ConversationID: testConv, Sequence: seq + 2, Event: terminal}
			if err := ui.consume(gatewayclient.Frame{Type: "event", Event: &event}); err != nil {
				t.Fatal(err)
			}
			ui.mu.Lock()
			active = ui.activePrompt
			ui.mu.Unlock()
			if active != "" || len(model.Snapshot().Permissions) != 0 {
				t.Fatal("terminal worker retained active work")
			}
		})
	}
}

func writeHUDPNG(canvas fyne.Canvas, path string) error {
	file, err := os.Create(path)
	if err != nil {
		return err
	}
	defer file.Close()
	return png.Encode(file, canvas.Capture())
}

func captureHUDState(t *testing.T, name string, canvas fyne.Canvas) {
	t.Helper()
	directory := os.Getenv("AMUX_HUD_SNAPSHOTS")
	if directory == "" {
		return
	}
	if err := os.MkdirAll(directory, 0700); err != nil {
		t.Fatal(err)
	}
	if err := writeHUDPNG(canvas, filepath.Join(directory, name+".png")); err != nil {
		t.Fatal(err)
	}
}

// messageLabel is the body of a rendered message card: its first label.
func messageLabel(object fyne.CanvasObject) *widget.Label {
	switch node := object.(type) {
	case *widget.Label:
		return node
	case *fyne.Container:
		for _, child := range node.Objects {
			if label := messageLabel(child); label != nil {
				return label
			}
		}
	}
	return nil
}

// messageText returns the body text of a message card, plain or formatted.
func messageText(object fyne.CanvasObject) string {
	switch node := object.(type) {
	case *widget.Label:
		return node.Text
	case *widget.RichText:
		return node.String()
	case *fyne.Container:
		for _, child := range node.Objects {
			if text := messageText(child); text != "" {
				return text
			}
		}
	}
	return ""
}

func waitForUI(t *testing.T, callbacks *uiCallbacks, timeout time.Duration, condition func() bool) {
	t.Helper()
	if !callbacks.wait(timeout, condition) {
		t.Fatal("timed out waiting for asynchronous UI action")
	}
}

func TestTranscriptOpensAtTailAndReadsMore(t *testing.T) {
	app := fynetest.NewApp()
	defer app.Quit()
	gateway := newFakeGateway(t)
	line := func(i int) storage.ConversationEvent {
		return storage.ConversationEvent{
			ID: strconv.Itoa(i), ConversationID: testConv, Sequence: int64(i),
			Event: conversation.Event{Kind: "user_message", SessionID: testSession, Text: "line " + strconv.Itoa(i)},
		}
	}
	for i := 1; i <= 120; i++ {
		gateway.events = append(gateway.events, line(i))
	}
	client, err := gatewayclient.New(gateway.server.URL, "fixture-token", nil)
	if err != nil {
		t.Fatal(err)
	}
	queue := newUICallbacks()
	view, err := New(Config{Client: client, Project: testProject, ConversationID: testConv, Dispatch: queue.dispatch})
	if err != nil {
		t.Fatal(err)
	}
	view.pageEvents = 30
	view.Start(t.Context())
	defer func() {
		view.Close()
		view.Wait()
		queue.pump()
	}()
	// shown lists the rendered message bodies and the navigation buttons around them.
	shown := func() (lines, buttons []string) {
		for _, object := range view.transcript.Objects {
			switch node := object.(type) {
			case *widget.Button:
				buttons = append(buttons, node.Text)
			case *fyne.Container:
				lines = append(lines, messageText(node))
			}
		}
		return lines, buttons
	}
	steps := []struct {
		name        string
		act         func()
		wantFirst   string
		wantLines   int
		wantButtons []string
		wantLoaded  int64
	}{
		{name: "opens on the last fifty lines", act: func() {}, wantFirst: "line 71", wantLines: 50, wantButtons: []string{"Read more"}, wantLoaded: 61},
		{name: "read more reveals loaded lines then fetches", act: func() { view.readMore() }, wantFirst: "line 21", wantLines: 100, wantButtons: []string{"Read more", "Jump to latest"}, wantLoaded: 1},
		{name: "read more reaches the start", act: func() { view.readMore() }, wantFirst: "line 1", wantLines: 120, wantButtons: []string{"Jump to latest"}, wantLoaded: 1},
		{name: "live output does not move an expanded window", act: func() {
			for i := 121; i <= 123; i++ {
				event := line(i)
				if err := view.consume(gatewayclient.Frame{Type: "event", Event: &event}); err != nil {
					t.Fatal(err)
				}
			}
			if got := len(queue.pending); got != 1 {
				t.Fatalf("streamed events scheduled %d UI refreshes, want one", got)
			}
		}, wantFirst: "line 1", wantLines: 123, wantButtons: []string{"Jump to latest"}, wantLoaded: 1},
		{name: "jump to latest restores the window", act: func() {
			view.transcript.Objects[len(view.transcript.Objects)-1].(*widget.Button).OnTapped()
		}, wantFirst: "line 74", wantLines: 50, wantButtons: []string{"Read more"}, wantLoaded: 1},
	}
	for _, step := range steps {
		step.act()
		ready := queue.wait(5*time.Second, func() bool {
			lines, _ := shown()
			return len(lines) == step.wantLines && lines[0] == step.wantFirst
		})
		lines, buttons := shown()
		if !ready {
			t.Fatalf("%s: transcript\n Recv: %#v\n Want %d lines from %#v", step.name, lines, step.wantLines, step.wantFirst)
		}
		if strings.Join(buttons, ",") != strings.Join(step.wantButtons, ",") {
			t.Fatalf("%s: buttons\n Recv: %#v\n Want %#v", step.name, buttons, step.wantButtons)
		}
		if got := view.model.First(); got != step.wantLoaded {
			t.Fatalf("%s: earliest loaded sequence\n Recv: %#v\n Want %#v", step.name, got, step.wantLoaded)
		}
	}
	gateway.mu.Lock()
	pages, streamAfter := strings.Join(gateway.pages, " "), strings.Join(gateway.streamAfter, " ")
	gateway.mu.Unlock()
	if want := "before=121&limit=30 before=91&limit=30 before=61&limit=30 before=31&limit=30"; pages != want {
		t.Fatalf("event pages\n Recv: %#v\n Want %#v", pages, want)
	}
	if streamAfter != "120" {
		t.Fatalf("live stream cursor\n Recv: %#v\n Want %#v", streamAfter, "120")
	}
}

func TestTranscriptRefreshRebuildsOnlyChangedItems(t *testing.T) {
	app := fynetest.NewApp()
	defer app.Quit()
	client, err := gatewayclient.New("http://127.0.0.1:1", "fixture-token", nil)
	if err != nil {
		t.Fatal(err)
	}
	view, err := New(Config{Client: client, Project: testProject, ConversationID: testConv, Model: newFixtureModel(t), Dispatch: func(f func()) { f() }})
	if err != nil {
		t.Fatal(err)
	}
	before := append([]fyne.CanvasObject(nil), view.transcript.Objects...)
	toolButton := view.toolButtons["tool-1"]
	delta := storage.ConversationEvent{ID: "delta", ConversationID: testConv, Sequence: 7, Event: conversation.Event{Kind: "text_delta", SessionID: testSession, MessageID: "assistant-1", Text: " Streaming more."}}
	if err := view.consume(gatewayclient.Frame{Type: "event", Event: &delta}); err != nil {
		t.Fatal(err)
	}
	after := view.transcript.Objects
	if len(after) != len(before) {
		t.Fatalf("rendered objects\n Recv: %#v\n Want %#v", len(after), len(before))
	}
	// Items: user message, tool call, assistant message, then the permission card.
	tests := []struct {
		name   string
		index  int
		reused bool
	}{
		{name: "untouched user message", index: 0, reused: true},
		{name: "untouched tool call", index: 1, reused: true},
		{name: "streamed assistant message", index: 2, reused: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := after[tt.index] == before[tt.index]; got != tt.reused {
				t.Errorf("object %d reused\n Recv: %#v\n Want %#v", tt.index, got, tt.reused)
			}
		})
	}
	if view.toolButtons["tool-1"] != toolButton {
		t.Fatal("a reused tool row lost its details button")
	}
	if body := messageText(after[2]); body != "I will inspect the repository. Streaming more." {
		t.Fatalf("streamed text\n Recv: %#v\n Want %#v", body, "I will inspect the repository. Streaming more.")
	}
}

func TestTranscriptFollowsLiveOutputUntilScrolledUp(t *testing.T) {
	app := fynetest.NewApp()
	defer app.Quit()
	client, err := gatewayclient.New("http://127.0.0.1:1", "fixture-token", nil)
	if err != nil {
		t.Fatal(err)
	}
	view, err := New(Config{Client: client, Project: testProject, ConversationID: testConv, Dispatch: func(f func()) { f() }})
	if err != nil {
		t.Fatal(err)
	}
	window := fynetest.NewWindow(view.Content())
	defer window.Close()
	window.Resize(fyne.NewSize(600, 400))
	sequence := int64(0)
	emit := func() {
		sequence++
		event := storage.ConversationEvent{
			ID: strconv.FormatInt(sequence, 10), ConversationID: testConv, Sequence: sequence,
			Event: conversation.Event{Kind: "user_message", SessionID: testSession, Text: "line"},
		}
		if err := view.consume(gatewayclient.Frame{Type: "event", Event: &event}); err != nil {
			t.Fatal(err)
		}
	}
	bottom := func() float32 { return view.scroll.Content.MinSize().Height - view.scroll.Size().Height }
	for range 30 {
		emit()
	}
	tests := []struct {
		name string
		act  func()
		want func() float32
	}{
		{name: "new output keeps the newest lines in view", act: emit, want: bottom},
		{name: "scrolling up stops following", act: func() { view.scroll.ScrollToTop(); emit() }, want: func() float32 { return 0 }},
		{name: "returning to the bottom follows again", act: func() { view.scroll.ScrollToBottom(); emit() }, want: bottom},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.act()
			if got, want := view.scroll.Offset.Y, tt.want(); got != want {
				t.Errorf("scroll offset\n Recv: %#v\n Want %#v", got, want)
			}
		})
	}
}

func TestTranscriptTextWrapsInsteadOfWideningThread(t *testing.T) {
	app := fynetest.NewApp()
	defer app.Quit()
	client, err := gatewayclient.New("http://127.0.0.1:1", "fixture-token", nil)
	if err != nil {
		t.Fatal(err)
	}
	view, err := New(Config{Client: client, Project: testProject, ConversationID: testConv, TaskTitle: strings.Repeat("title ", 80), Dispatch: func(f func()) { f() }})
	if err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("unwrapped conversation text ", 40)
	objects := []fyne.CanvasObject{
		view.renderItem(chat.Item{ID: "system", Kind: "system", Failed: true, Expanded: true, Title: long, Text: long, Steps: []string{long}}, true),
		view.renderItem(chat.Item{Kind: "message", Role: "assistant", Text: long, Status: long}, false),
		view.renderPermission(chat.Permission{EventID: "p1", Title: long}),
		view.Content(),
	}
	for i, object := range objects {
		if width := object.MinSize().Width; width > 400 {
			t.Fatalf("object %d needs width %.0f; long text must wrap", i, width)
		}
	}
}

func TestToolSummaryNamesTheToolAndItsOneLine(t *testing.T) {
	tests := []struct {
		name        string
		item        chat.Item
		wantName    string
		wantSummary string
	}{
		{name: "shell tool shows its command", item: chat.Item{Title: "Bash", Command: "go  test\n./...", Input: json.RawMessage(`{"command":"go test ./..."}`)}, wantName: "Bash", wantSummary: "go test ./..."},
		{name: "Codex command execution is a shell call", item: chat.Item{Title: "go test ./...", Command: "go test ./..."}, wantName: "shell", wantSummary: "go test ./..."},
		{name: "amux tool shows its arguments", item: chat.Item{Title: "mcp__amux__task_get", Amux: true, Input: json.RawMessage(`{"task_id":"t1"}`)}, wantName: "mcp__amux__task_get", wantSummary: `{"task_id":"t1"}`},
		{name: "empty arguments add nothing", item: chat.Item{Title: "mcp__amux__task_list", Amux: true, Input: json.RawMessage(`{}`)}, wantName: "mcp__amux__task_list"},
		{name: "untitled tool", item: chat.Item{}, wantName: "Tool call"},
		{name: "long command is cut to one short line", item: chat.Item{Title: "Bash", Command: strings.Repeat("x", 120)}, wantName: "Bash", wantSummary: strings.Repeat("x", 79) + "…"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			name, summary := toolSummary(tt.item)
			if name != tt.wantName || summary != tt.wantSummary {
				t.Errorf("toolSummary()\n Recv: %#v, %#v\n Want %#v, %#v", name, summary, tt.wantName, tt.wantSummary)
			}
		})
	}
}

func TestSystemBlockUpdatesInPlaceWhileStreaming(t *testing.T) {
	app := fynetest.NewApp()
	defer app.Quit()
	client, err := gatewayclient.New("http://127.0.0.1:1", "fixture-token", nil)
	if err != nil {
		t.Fatal(err)
	}
	view, err := New(Config{Client: client, Project: testProject, ConversationID: testConv, Dispatch: func(f func()) { f() }})
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name        string
		event       conversation.Event
		wantObjects int
		wantBlocks  int
		wantKept    bool
		wantCaption string
	}{
		{name: "message", event: conversation.Event{Kind: "user_message", SessionID: testSession, MessageID: "user", Text: "Start"}, wantObjects: 1, wantCaption: "Expand all"},
		{name: "first step opens a block", event: conversation.Event{Kind: "state", Status: "worker_starting", Text: "Agent starting: connect"}, wantObjects: 2, wantBlocks: 1, wantKept: true, wantCaption: "Expand all"},
		{name: "next step updates the block", event: conversation.Event{Kind: "state", Status: "worker_starting", Text: "Agent starting: checkout"}, wantObjects: 2, wantBlocks: 1, wantKept: true, wantCaption: "Expand all"},
		{name: "failure joins the block", event: conversation.Event{Kind: "local_error", Status: "worker_failed", Text: "Agent checkout failed: locked"}, wantObjects: 2, wantBlocks: 1, wantKept: true, wantCaption: "Expand all"},
		{name: "another error joins the same block", event: conversation.Event{Kind: "local_error", Status: "worker_failed", Text: "Agent checkout failed: locked"}, wantObjects: 2, wantBlocks: 1, wantKept: true, wantCaption: "Expand all"},
		{name: "silent event adds nothing", event: conversation.Event{Kind: "turn_started", SessionID: testSession}, wantObjects: 2, wantBlocks: 1, wantKept: true, wantCaption: "Expand all"},
	}
	var first fyne.CanvasObject
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := view.model.Apply(storage.ConversationEvent{ID: "event-" + strconv.Itoa(i+1), ConversationID: testConv, Sequence: int64(i + 1), Event: tt.event}); err != nil {
				t.Fatal(err)
			}
			view.refresh()
			objects := view.transcript.Objects
			kept := first != nil && len(objects) > 0 && objects[0] == first
			if len(objects) != tt.wantObjects || len(view.systemButtons) != tt.wantBlocks || kept != tt.wantKept || view.expandToggle.Text != tt.wantCaption {
				t.Errorf("transcript\n Recv: %#v objects, %#v system blocks, first kept %#v, caption %#v\n Want %#v objects, %#v system blocks, first kept %#v, caption %#v",
					len(objects), len(view.systemButtons), kept, view.expandToggle.Text, tt.wantObjects, tt.wantBlocks, tt.wantKept, tt.wantCaption)
			}
			if len(objects) > 0 {
				first = objects[0]
			}
		})
	}
}

func TestDismissedNoticesFreeTranscriptWindow(t *testing.T) {
	app := fynetest.NewApp()
	defer app.Quit()
	client, err := gatewayclient.New("http://127.0.0.1:1", "fixture-token", nil)
	if err != nil {
		t.Fatal(err)
	}
	view, err := New(Config{Client: client, Project: testProject, ConversationID: testConv, Dispatch: func(f func()) { f() }})
	if err != nil {
		t.Fatal(err)
	}
	defer view.Close()
	apply := func(event conversation.Event) {
		t.Helper()
		sequence := view.model.Sequence() + 1
		if err := view.model.Apply(storage.ConversationEvent{ID: strconv.FormatInt(sequence, 10), ConversationID: testConv, Sequence: sequence, Event: event}); err != nil {
			t.Fatal(err)
		}
	}
	apply(conversation.Event{Kind: "user_message", SessionID: testSession, Text: "Original message"})
	for i := 0; i < chat.WindowLines+1; i++ {
		apply(conversation.Event{Kind: "state", Status: "worker_disconnected", Text: "Gateway connection interrupted: " + strconv.Itoa(i)})
		apply(conversation.Event{Kind: "state", Status: "worker_connected", Text: "Gateway connection established"})
	}
	view.refreshTranscript()
	for _, n := range view.notices {
		n.expires = time.Now().Add(-noticeFade - time.Second)
	}
	view.refreshTranscript()
	if len(view.systemButtons) != 0 || view.expandToggle.Visible() || len(view.transcript.Objects) != 1 {
		t.Fatalf("dismissed notices still occupy transcript: %d blocks, %d objects, toggle %v", len(view.systemButtons), len(view.transcript.Objects), view.expandToggle.Visible())
	}
	if view.model.Sequence() != 1+2*(chat.WindowLines+1) {
		t.Fatal("dismissing notices changed durable transcript")
	}
	// Expanding the remaining visible blocks must not resurrect dismissed ones.
	view.toggleAllBlocks()
	if len(view.systemButtons) != 0 {
		t.Fatal("expand all resurrected dismissed notices")
	}
}

func TestReadMoreFetchesAfterNoticeDismissal(t *testing.T) {
	app := fynetest.NewApp()
	defer app.Quit()
	gateway := newFakeGateway(t)
	for i := 1; i <= 240; i++ {
		event := conversation.Event{Kind: "user_message", SessionID: testSession, Text: "Message " + strconv.Itoa(i)}
		if i > 120 && i%2 == 1 {
			event.Kind, event.Text = "state", "Informational notice"
		}
		gateway.events = append(gateway.events, storage.ConversationEvent{ID: strconv.Itoa(i), ConversationID: testConv, Sequence: int64(i), Event: event})
	}
	client, err := gatewayclient.New(gateway.server.URL, "fixture-token", nil)
	if err != nil {
		t.Fatal(err)
	}
	queue := newUICallbacks()
	view, err := New(Config{Client: client, Project: testProject, ConversationID: testConv, Dispatch: queue.dispatch})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { view.Close(); view.Wait(); queue.pump() }()
	view.pageEvents = 30
	if err := view.model.Prepend(gateway.events[120:]); err != nil {
		t.Fatal(err)
	}
	view.refreshTranscript()
	for _, n := range view.notices {
		n.expires = time.Now().Add(-noticeFade - time.Second)
	}
	view.refreshTranscript()
	view.readMore()
	if !view.loadingOlder {
		t.Fatal("dismissed notices prevented fetching older messages")
	}
	waitForUI(t, queue, 5*time.Second, func() bool { return !view.loadingOlder })
	if first := view.model.First(); first >= 121 {
		t.Errorf("first loaded event after read more\n Recv: %#v\n Want below 121", first)
	}
}
