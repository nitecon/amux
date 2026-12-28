package hud

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/widget"
	"github.com/google/uuid"
	"github.com/nitecon/amux/desktop/chat"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/tasks/submission"
	"github.com/nitecon/amux/worker/conversation"
)

// Config identifies a remote conversation. Dispatch is mainly useful to make
// widget updates deterministic in tests; normal applications use fyne.Do.
type conversationClient interface {
	Conversation(context.Context, string, string) (*storage.Conversation, error)
	Task(context.Context, string, string) (*storage.Task, error)
	Stream(context.Context, string, string, gatewayclient.Cursor, func(gatewayclient.Frame) error) error
	Enqueue(context.Context, string, string, string, conversation.Command) error
	UploadAttachment(context.Context, []byte) (string, error)
	ConversationEventsBefore(context.Context, string, string, int64, int64, int) ([]storage.ConversationEvent, error)
}

type Config struct {
	Client         conversationClient
	Project        string
	ConversationID string
	TaskTitle      string
	// Empty replaces the text shown while the transcript has no content.
	Empty    string
	ReadOnly bool
	Model    *chat.Model
	Dispatch func(func())
	// ToolApprovalsPath is the shared preferences file that stores
	// "Always allow" rules. Empty hides the option.
	ToolApprovalsPath     string
	ToolApprovalDirectory string
}

type approvalRuleDraft struct {
	pattern, directory string
}

type UI struct {
	client            conversationClient
	project           string
	conversationID    string
	model             *chat.Model
	dispatch          func(func())
	commandRetryDelay time.Duration
	pageEvents        int

	root                    *fyne.Container
	transcript              *fyne.Container
	scroll                  *container.Scroll
	connection              *widget.Label
	heading                 *widget.Label
	composer                *conversationComposer
	sendButton              *widget.Button
	cancelButton            *widget.Button
	status                  *widget.Label
	toolButtons             map[string]*widget.Button
	permissionButtons       map[string]*widget.Button
	permissionDetailButtons map[string]*widget.Button
	expandedPermissions     map[string]bool
	toolApprovalsPath       string
	toolApprovalDirectory   string
	approvalRuleDrafts      map[string]approvalRuleDraft
	empty                   string
	// lines is the line budget of the transcript window: one page while the
	// view follows live output, more after "Read more".
	lines int
	// total is the line count of the loaded transcript at the last render.
	total          int
	loadingOlder   bool
	rendered       map[string]renderedItem
	refreshPending atomic.Bool

	ctx           context.Context
	cancel        context.CancelFunc
	mu            sync.Mutex
	cursor        gatewayclient.Cursor
	pendingPrompt string
	pendingText   string
	activePrompt  string
	started       bool
	closing       bool
	wg            sync.WaitGroup
}

func New(config Config) (*UI, error) {
	if config.Client == nil || strings.TrimSpace(config.Project) == "" || strings.TrimSpace(config.ConversationID) == "" {
		return nil, fmt.Errorf("desktop chat requires a gateway client, project and conversation")
	}
	if config.Model == nil {
		config.Model = chat.New()
	}
	dispatch := config.Dispatch
	if dispatch == nil {
		dispatch = fyne.Do
	}
	u := &UI{
		client: config.Client, project: config.Project, conversationID: config.ConversationID,
		model: config.Model, dispatch: dispatch, commandRetryDelay: 200 * time.Millisecond, pageEvents: conversationPageEvents, lines: chat.WindowLines, empty: config.Empty, rendered: map[string]renderedItem{}, toolButtons: map[string]*widget.Button{}, permissionButtons: map[string]*widget.Button{}, permissionDetailButtons: map[string]*widget.Button{}, expandedPermissions: map[string]bool{},
		toolApprovalsPath: config.ToolApprovalsPath, toolApprovalDirectory: config.ToolApprovalDirectory, approvalRuleDrafts: map[string]approvalRuleDraft{},
		heading: selectableLabel(config.TaskTitle), connection: widget.NewLabel("Ready to connect"),
		transcript: container.NewVBox(), status: wrappedLabel(""),
	}
	if strings.TrimSpace(config.TaskTitle) == "" {
		u.heading.SetText(config.Project + " · " + shortID(config.ConversationID))
	}
	u.ctx, u.cancel = context.WithCancel(context.Background())
	u.heading.TextStyle = fyne.TextStyle{Bold: true}
	u.heading.Wrapping = fyne.TextWrapWord
	u.composer = &conversationComposer{pasteEntry: pasteEntry{Entry: widget.Entry{MultiLine: true}, attach: u.attachPastedImage}, submit: u.Submit}
	u.composer.ExtendBaseWidget(u.composer)
	u.composer.SetPlaceHolder("Message the agent…")
	u.composer.Wrapping = fyne.TextWrapWord
	u.composer.OnChanged = func(text string) {
		u.model.SetDraft(text)
		u.updateButtons()
	}
	u.sendButton = widget.NewButton("Send", u.Submit)
	u.cancelButton = widget.NewButton("Stop", u.CancelPrompt)
	u.sendButton.Importance = widget.HighImportance
	if u.empty == "" {
		u.empty = "No messages yet. Start with a prompt below."
	}
	u.scroll = container.NewVScroll(u.transcript)
	composerRow := container.NewBorder(nil, nil, nil, container.NewHBox(u.cancelButton, u.sendButton), u.composer)
	footer := container.NewVBox(u.status)
	if !config.ReadOnly {
		footer.Add(composerRow)
		hint := widget.NewLabel("Enter to send · Shift+Enter for a new line")
		hint.Importance = widget.LowImportance
		footer.Add(hint)
	}
	u.root = container.NewBorder(container.NewVBox(u.heading, u.connection, widget.NewSeparator()), footer, nil, nil, browserPanel(u.scroll))
	u.refresh()
	u.updateButtons()
	return u, nil
}

func (u *UI) Content() fyne.CanvasObject { return u.root }

// Start performs metadata lookup and subscribes to the durable event stream.
func (u *UI) Start(parent context.Context) {
	u.mu.Lock()
	if u.started || u.closing {
		u.mu.Unlock()
		return
	}
	u.started = true
	if u.cancel != nil {
		u.cancel()
	}
	u.ctx, u.cancel = context.WithCancel(parent)
	u.mu.Unlock()
	u.launch(func(ctx context.Context) { u.loadConversation(ctx) })
	u.launch(func(ctx context.Context) { u.stream(ctx) })
}

func (u *UI) Close() {
	u.mu.Lock()
	u.closing = true
	u.started = false
	cancel := u.cancel
	u.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// Wait drains background network and command goroutines after Close.
func (u *UI) Wait() { u.wg.Wait() }

func (u *UI) launch(run func(context.Context)) {
	u.mu.Lock()
	if u.closing {
		u.mu.Unlock()
		return
	}
	ctx := u.ctx
	u.wg.Add(1)
	u.mu.Unlock()
	go func() {
		defer u.wg.Done()
		run(ctx)
	}()
}

func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

func (u *UI) loadConversation(ctx context.Context) {
	conversationInfo, err := u.client.Conversation(ctx, u.project, u.conversationID)
	if err != nil {
		if ctx.Err() == nil {
			u.setStatus("Conversation details unavailable: " + err.Error())
		}
		return
	}
	if conversationInfo.ProjectIdent != u.project || conversationInfo.ID != u.conversationID {
		u.setStatus("Gateway returned a different conversation.")
		return
	}
	if conversationInfo.WorkingDirectory != "" {
		u.dispatch(func() {
			u.toolApprovalDirectory = conversationInfo.WorkingDirectory
			u.refresh()
		})
	}
	if conversationInfo.TaskID == "" {
		return
	}
	task, err := u.client.Task(ctx, u.project, conversationInfo.TaskID)
	if err != nil {
		if ctx.Err() == nil {
			u.setStatus("Task details unavailable: " + err.Error())
		}
		return
	}
	if task != nil {
		title := strings.TrimSpace(task.Title)
		if title == "" {
			title = u.project
		}
		title += " · " + shortID(u.conversationID)
		u.dispatch(func() { u.heading.SetText(title) })
	}
}

func (u *UI) stream(ctx context.Context) {
	delay := 200 * time.Millisecond
	for ctx.Err() == nil {
		u.setConnection("Connecting…")
		err := u.openTail(ctx)
		sequence := u.model.Sequence()
		u.mu.Lock()
		cursor := u.cursor
		cursor.Events = sequence
		u.mu.Unlock()
		if err == nil {
			err = u.client.Stream(ctx, u.project, u.conversationID, cursor, u.consume)
		}
		if ctx.Err() != nil {
			return
		}
		if errors.Is(err, gatewayclient.ErrConversationReset) {
			delay = 200 * time.Millisecond
			continue
		}
		var response *gatewayclient.HTTPError
		if errors.As(err, &response) && response.Status == 409 && cursor.Generation != 0 {
			if current, lookupErr := u.client.Conversation(ctx, u.project, u.conversationID); lookupErr == nil && current.Generation > cursor.Generation {
				u.resetTranscript(current.Generation)
				continue
			}
		}
		if err != nil && !gatewayclient.Retryable(err) {
			u.setConnection("Connection stopped")
			u.setStatus("Conversation stream: " + err.Error())
			return
		}
		u.setConnection("Reconnecting…")
		if !wait(ctx, delay) {
			return
		}
		if delay < 5*time.Second {
			delay *= 2
			if delay > 5*time.Second {
				delay = 5 * time.Second
			}
		}
	}
}

// conversationPageEvents is the gateway's largest page. Each streamed delta is
// one event, so a page can hold only a few lines of text.
const conversationPageEvents = 1000

// openTail loads the newest lines of a transcript that has nothing loaded, so
// the stream starts at the watermark instead of replaying the whole history.
func (u *UI) openTail(ctx context.Context) error {
	if u.model.Sequence() != 0 {
		return nil
	}
	info, err := u.client.Conversation(ctx, u.project, u.conversationID)
	if err != nil {
		return err
	}
	u.mu.Lock()
	u.cursor.Generation = info.Generation
	u.mu.Unlock()
	if err := u.loadOlder(ctx, info.Watermark, chat.WindowLines); err != nil {
		return err
	}
	u.queueTranscriptRefresh()
	return nil
}

func (u *UI) loadOlder(ctx context.Context, watermark int64, lines int) error {
	u.mu.Lock()
	generation := u.cursor.Generation
	u.mu.Unlock()
	return u.model.LoadOlder(ctx, watermark, lines, func(ctx context.Context, before int64) ([]storage.ConversationEvent, error) {
		return u.client.ConversationEventsBefore(ctx, u.project, u.conversationID, generation, before, u.pageEvents)
	})
}

func (u *UI) consume(frame gatewayclient.Frame) error {
	switch frame.Type {
	case "ready":
		u.mu.Lock()
		u.cursor.Generation = frame.Generation
		u.mu.Unlock()
		u.setConnection("Gateway connected")
	case "reset":
		u.resetTranscript(frame.Generation)
	case "owner":
		u.model.ClearPermissions()
		u.mu.Lock()
		u.activePrompt = ""
		u.mu.Unlock()
		u.setStatus("Agent changed; pending approvals cleared.")
		u.dispatch(func() { clear(u.expandedPermissions); u.refresh(); u.updateButtons() })
	case "event":
		if frame.Event == nil {
			return fmt.Errorf("gateway sent an empty event frame")
		}
		if frame.Event.Event.Kind == "local_error" {
			u.setStatus(frame.Event.Event.Text)
		}
		if err := u.model.Apply(*frame.Event); err != nil {
			return err
		}
		u.mu.Lock()
		u.cursor.Events = frame.Event.Sequence
		event := frame.Event.Event
		if event.Kind == "turn_completed" || event.Kind == "owner_handoff" || (conversation.IsWorkerLifecycle(event) && (event.Status == "worker_failed" || event.Status == "worker_stopped")) {
			u.activePrompt = ""
		}
		u.mu.Unlock()
		u.queueTranscriptRefresh()
	case "command":
		if frame.Command == nil {
			return fmt.Errorf("gateway sent an empty command frame")
		}
		u.mu.Lock()
		u.cursor.Commands = frame.Command.Revision
		if frame.Command.Command.Kind == "prompt" {
			if (frame.Command.State == "claimed" || frame.Command.State == "running") && (u.activePrompt == "" || u.activePrompt == frame.Command.ID) {
				u.activePrompt = frame.Command.ID
			} else if frame.Command.State != "queued" && u.activePrompt == frame.Command.ID {
				u.activePrompt = ""
			}
		}
		u.mu.Unlock()
		u.dispatch(u.updateButtons)
	}
	return nil
}

func (u *UI) resetTranscript(generation int64) {
	u.model.ResetTranscript()
	u.mu.Lock()
	u.cursor = gatewayclient.Cursor{Generation: generation}
	u.pendingPrompt, u.pendingText, u.activePrompt = "", "", ""
	u.mu.Unlock()
	u.dispatch(func() {
		clear(u.expandedPermissions)
		u.lines, u.total = chat.WindowLines, 0
		u.refresh()
		u.updateButtons()
	})
}

type conversationComposer struct {
	pasteEntry
	submit func()
}

func (e *conversationComposer) TypedKey(key *fyne.KeyEvent) {
	var modifiers fyne.KeyModifier
	if driver, ok := fyne.CurrentApp().Driver().(desktop.Driver); ok {
		modifiers = driver.CurrentKeyModifiers()
	}
	e.typedKey(key, modifiers)
}

func (e *conversationComposer) typedKey(key *fyne.KeyEvent, modifiers fyne.KeyModifier) {
	if (key.Name == fyne.KeyReturn || key.Name == fyne.KeyEnter) && modifiers == 0 {
		if !e.Disabled() {
			e.submit()
		}
		return
	}
	e.Entry.TypedKey(key)
}

func (u *UI) Submit() {
	u.mu.Lock()
	if !u.started {
		u.mu.Unlock()
		return
	}
	if u.pendingPrompt != "" {
		u.mu.Unlock()
		return
	}
	draftText := u.model.Draft()
	draft := strings.TrimSpace(draftText)
	if draft == "" {
		u.mu.Unlock()
		return
	}
	id := uuid.NewString()
	u.pendingPrompt, u.pendingText = id, draftText
	u.mu.Unlock()
	u.setStatus("Sending prompt…")
	u.dispatch(u.updateButtons)
	text := u.composer.withAttachments(draft)
	u.launch(func(ctx context.Context) { u.enqueue(ctx, id, conversation.Command{Kind: "prompt", Text: text}, true) })
}

func (u *UI) attachPastedImage(image []byte) {
	u.setStatus("Attaching pasted image…")
	u.launch(func(ctx context.Context) {
		id, err := uploadPastedImage(ctx, u.client, image)
		u.dispatch(func() {
			if err != nil {
				u.status.SetText("Pasted image was not attached: " + err.Error())
				return
			}
			u.status.SetText("")
			u.composer.insertAttachment(id)
		})
	})
}

func (u *UI) CancelPrompt() {
	u.mu.Lock()
	if !u.started {
		u.mu.Unlock()
		return
	}
	id := u.activePrompt
	u.mu.Unlock()
	if id == "" {
		return
	}
	u.setStatus("Cancelling prompt…")
	commandID := uuid.NewString()
	u.launch(func(ctx context.Context) {
		u.enqueue(ctx, commandID, conversation.Command{Kind: "cancel", PromptCommandID: id}, false)
	})
}

func (u *UI) choosePermission(permission chat.Permission, optionID string) {
	u.mu.Lock()
	if !u.started {
		u.mu.Unlock()
		return
	}
	u.mu.Unlock()
	commandID := uuid.NewString()
	u.launch(func(ctx context.Context) {
		u.enqueue(ctx, commandID, conversation.Command{Kind: "permission", PermissionEventID: permission.EventID, OptionID: optionID}, false)
	})
}

func (u *UI) enqueue(ctx context.Context, id string, command conversation.Command, prompt bool) {
	delay := u.commandRetryDelay
	for ctx.Err() == nil {
		err := u.client.Enqueue(ctx, u.project, u.conversationID, id, command)
		if err == nil {
			if prompt {
				u.mu.Lock()
				text := u.pendingText
				u.pendingPrompt, u.pendingText = "", ""
				u.mu.Unlock()
				if u.model.Draft() == text {
					u.model.SetDraft("")
					u.dispatch(func() { u.composer.SetText(""); u.refresh(); u.updateButtons() })
				} else {
					u.dispatch(u.updateButtons)
				}
			}
			u.setStatus("")
			u.dispatch(u.updateButtons)
			return
		}
		if !gatewayclient.Retryable(err) {
			u.setStatus("Command not accepted: " + err.Error())
			if prompt {
				u.mu.Lock()
				u.pendingPrompt = ""
				u.mu.Unlock()
				u.dispatch(u.updateButtons)
			}
			return
		}
		u.setConnection("Reconnecting…")
		if !wait(ctx, delay) {
			return
		}
		if delay < 5*time.Second {
			delay *= 2
			if delay > 5*time.Second {
				delay = 5 * time.Second
			}
		}
	}
}

func wait(ctx context.Context, duration time.Duration) bool {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}

func (u *UI) queueTranscriptRefresh() {
	if u.refreshPending.Swap(true) {
		return
	}
	u.dispatch(func() {
		u.refreshPending.Store(false)
		u.refresh()
		u.updateButtons()
	})
}

// renderedItem keeps an item's widgets so a refresh rebuilds only the items
// that changed, which while streaming is the last one.
type renderedItem struct {
	key    itemKey
	object fyne.CanvasObject
	tool   *widget.Button
}

type itemKey struct {
	role, text, title, command, status, author string
	expanded                                   bool
	details                                    int
}

func (u *UI) refresh() {
	u.refreshTranscript()
}

func (u *UI) refreshTranscript() {
	if total := u.model.Lines(); !u.loadingOlder {
		if u.lines > chat.WindowLines && total > u.total {
			// New output must not push the lines the user is reading out of an
			// expanded window.
			u.lines += total - u.total
		}
		u.total = total
	}
	// Follow new output unless the user expanded the window or scrolled up. A
	// view that has not been laid out yet has no scroll position to keep.
	viewport := u.scroll.Size().Height
	follow := u.lines == chat.WindowLines && (viewport == 0 || u.scroll.Offset.Y >= u.scroll.Content.MinSize().Height-viewport-1)
	snapshot, more := u.model.Tail(u.lines)
	u.toolButtons = map[string]*widget.Button{}
	u.permissionButtons = map[string]*widget.Button{}
	u.permissionDetailButtons = map[string]*widget.Button{}
	rendered := make(map[string]renderedItem, len(snapshot.Items))
	objects := make([]fyne.CanvasObject, 0, len(snapshot.Items)+len(snapshot.Permissions)+2)
	if more || u.model.First() > 1 {
		objects = append(objects, widget.NewButton("Read more", u.readMore))
	}
	for _, item := range snapshot.Items {
		id := item.Kind + "\x00" + item.ID
		key := itemKey{role: item.Role, text: item.Text, title: item.Title, command: item.Command, status: item.Status, expanded: item.Expanded, details: len(item.Details)}
		if item.Author != nil {
			key.author = item.Author.DisplayName
		}
		entry, cached := u.rendered[id]
		if _, repeated := rendered[id]; !cached || repeated || entry.key != key {
			entry = renderedItem{key: key, object: u.renderItem(item)}
			if item.Kind == "tool" {
				entry.tool = u.toolButtons[item.ToolCallID]
			}
		}
		if _, repeated := rendered[id]; !repeated {
			rendered[id] = entry
		}
		if entry.tool != nil {
			u.toolButtons[item.ToolCallID] = entry.tool
		}
		if entry.object != nil {
			objects = append(objects, entry.object)
		}
	}
	u.rendered = rendered
	if u.lines > chat.WindowLines {
		objects = append(objects, widget.NewButton("Jump to latest", func() {
			u.lines = chat.WindowLines
			u.refreshTranscript()
			u.scroll.ScrollToBottom()
		}))
	}
	for _, permission := range snapshot.Permissions {
		objects = append(objects, u.renderPermission(permission))
	}
	if len(objects) == 0 {
		objects = append(objects, widget.NewLabel(u.empty))
	}
	u.transcript.Objects = objects
	u.transcript.Refresh()
	u.scroll.Refresh()
	if follow {
		u.scroll.ScrollToBottom()
	}
}

// readMore reveals one more page of lines above the window, fetching older
// events when the loaded transcript does not cover them.
func (u *UI) readMore() {
	if u.loadingOlder {
		return
	}
	u.lines += chat.WindowLines
	if u.total >= u.lines || u.model.First() <= 1 {
		u.refreshTranscript()
		u.scroll.ScrollToTop()
		return
	}
	u.loadingOlder = true
	lines := u.lines
	u.launch(func(ctx context.Context) {
		err := u.loadOlder(ctx, 0, lines)
		u.dispatch(func() {
			u.loadingOlder = false
			if err != nil && ctx.Err() == nil {
				u.status.SetText("Older output unavailable: " + err.Error())
			}
			u.total = u.model.Lines()
			u.refreshTranscript()
			u.scroll.ScrollToTop()
		})
	})
}

func (u *UI) renderItem(item chat.Item) fyne.CanvasObject {
	switch item.Kind {
	case "tool":
		label := item.Title
		if item.Command != "" {
			label = item.Command
		}
		if label == "" {
			label = "Tool call"
		}
		label = toolPreview(label)
		if item.Status != "" {
			label += " · " + item.Status
		}
		caption := "Inspect details"
		if item.Expanded {
			caption = "Hide details"
		}
		button := widget.NewButton(caption, func() {
			_ = u.model.SetExpanded(item.ToolCallID, !item.Expanded)
			u.dispatch(u.refreshTranscript)
		})
		button.Importance = widget.LowImportance
		u.toolButtons[item.ToolCallID] = button
		preview := selectableLabel(label)
		preview.Truncation = fyne.TextTruncateEllipsis
		if item.Command != "" {
			preview.TextStyle = fyne.TextStyle{Monospace: true}
		}
		row := container.NewBorder(nil, nil, selectableLabel("Tool"), button, preview)
		if item.Expanded {
			var details any
			text := string(item.Details)
			if json.Unmarshal(item.Details, &details) == nil {
				if pretty, err := json.MarshalIndent(details, "", "  "); err == nil {
					text = string(pretty)
				}
			}
			detail := wrappedLabel(text)
			detail.TextStyle = fyne.TextStyle{Monospace: true}
			expanded := container.NewVBox(row)
			if item.Command != "" {
				command := wrappedLabel(item.Command)
				command.TextStyle = fyne.TextStyle{Monospace: true}
				expanded.Add(command)
			}
			if item.Text != "" {
				output := wrappedLabel(item.Text)
				output.TextStyle = fyne.TextStyle{Monospace: true}
				expanded.Add(output)
			}
			if item.Text == "" {
				expanded.Add(detail)
			} else {
				expanded.Add(widget.NewAccordion(widget.NewAccordionItem("Provider details", detail)))
			}
			return expanded
		}
		return row
	case "state":
		if item.Text == "" && item.Title == "" &&
			!strings.Contains(strings.ToLower(item.Status), "error") &&
			!strings.Contains(strings.ToLower(item.Status), "failed") {
			return nil
		}
		text := item.Text
		if text == "" {
			text = item.Title
		}
		if text == "" {
			text = item.Status
		}
		if strings.TrimSpace(text) == "" {
			return nil
		}
		return wrappedLabel("•  " + text)
	default:
		if strings.TrimSpace(item.Text) == "" {
			return nil
		}
		role := item.Role
		if role == "" {
			role = "Assistant"
		} else {
			role = strings.ToUpper(role[:1]) + role[1:]
		}
		if item.Role == "assistant" && item.Author != nil && item.Author.DisplayName != "" {
			role = item.Author.DisplayName
		}
		header := selectableLabel(role)
		header.TextStyle = fyne.TextStyle{Bold: true}
		body := wrappedLabel(item.Text)
		if item.Kind == "reasoning" {
			body.TextStyle = fyne.TextStyle{Italic: true}
		}
		if item.Status != "" {
			return container.NewVBox(header, body, wrappedLabel(item.Status))
		}
		return container.NewVBox(header, body)
	}
}

func toolPreview(text string) string {
	const limit = 80
	oneLine := strings.Join(strings.Fields(text), " ")
	chars := []rune(oneLine)
	if len(chars) <= limit {
		return oneLine
	}
	return string(chars[:limit-1]) + "…"
}

func (u *UI) renderPermission(permission chat.Permission) fyne.CanvasObject {
	title := permission.Title
	if title == "" {
		title = "Agent requests permission"
	}
	buttons := make([]fyne.CanvasObject, 0, len(permission.Options))
	for _, option := range permission.Options {
		option := option
		name := option.Name
		if name == "" {
			name = option.ID
		}
		button := widget.NewButton(name, func() { u.choosePermission(permission, option.ID) })
		u.permissionButtons[permission.EventID+"/"+option.ID] = button
		buttons = append(buttons, button)
	}
	inspectText := "Inspect request details"
	if u.expandedPermissions[permission.EventID] {
		inspectText = "Hide request details"
	}
	inspect := widget.NewButton(inspectText, func() {
		u.expandedPermissions[permission.EventID] = !u.expandedPermissions[permission.EventID]
		u.dispatch(u.refresh)
	})
	u.permissionDetailButtons[permission.EventID] = inspect
	content := []fyne.CanvasObject{container.NewHBox(buttons...), inspect}
	content = append(content, u.renderApprovalRule(permission)...)
	if u.expandedPermissions[permission.EventID] {
		var details any
		text := string(permission.Details)
		if text == "" {
			text = "No structured request details were provided."
		}
		if json.Unmarshal(permission.Details, &details) == nil {
			if pretty, err := json.MarshalIndent(details, "", "  "); err == nil {
				text = string(pretty)
			}
		}
		detail := wrappedLabel(text)
		detail.TextStyle = fyne.TextStyle{Monospace: true}
		content = append(content, detail)
	}
	content = append([]fyne.CanvasObject{wrappedLabel(title)}, content...)
	return widget.NewCard("Permission required", "", container.NewVBox(content...))
}

// renderApprovalRule offers an editable "Always allow" rule prefilled with the
// requested command, so the user can widen it (for example to "git grep *")
// before saving it and approving this request.
func (u *UI) renderApprovalRule(permission chat.Permission) []fyne.CanvasObject {
	event := conversation.Event{Data: permission.Details}
	subject := submission.ToolApprovalSubject(event)
	directory := submission.ToolApprovalDirectory(event, u.toolApprovalDirectory)
	allow := ""
	for _, option := range permission.Options {
		if option.Kind == "allow_once" {
			allow = option.ID
			break
		}
	}
	if u.toolApprovalsPath == "" || subject == "" || allow == "" {
		return nil
	}
	draft, editing := u.approvalRuleDrafts[permission.EventID]
	if !editing {
		return []fyne.CanvasObject{widget.NewButton("Always allow…", func() {
			u.approvalRuleDrafts[permission.EventID] = approvalRuleDraft{submission.ToolApprovalRuleDraft(subject), directory}
			u.dispatch(u.refresh)
		})}
	}
	entry := widget.NewEntry()
	entry.SetText(draft.pattern)
	entry.OnChanged = func(text string) {
		draft := u.approvalRuleDrafts[permission.EventID]
		draft.pattern = text
		u.approvalRuleDrafts[permission.EventID] = draft
	}
	directoryEntry := widget.NewEntry()
	directoryEntry.SetPlaceHolder("Absolute directory for this rule")
	directoryEntry.SetText(draft.directory)
	directoryEntry.OnChanged = func(text string) {
		draft := u.approvalRuleDrafts[permission.EventID]
		draft.directory = text
		u.approvalRuleDrafts[permission.EventID] = draft
	}
	save := widget.NewButton("Save rule and allow", func() {
		rule, path, directory := entry.Text, u.toolApprovalsPath, directoryEntry.Text
		u.launch(func(context.Context) {
			if !submission.MatchToolApproval([]string{rule}, subject) {
				u.dispatch(func() { u.status.SetText("Approval rule must match this request before it can be saved.") })
				return
			}
			if err := submission.AddDirectoryToolApproval(path, directory, rule); err != nil {
				u.dispatch(func() { u.status.SetText("Approval rule was not saved: " + err.Error()) })
				return
			}
			u.dispatch(func() {
				delete(u.approvalRuleDrafts, permission.EventID)
				u.choosePermission(permission, allow)
			})
		})
	})
	cancel := widget.NewButton("Cancel", func() {
		delete(u.approvalRuleDrafts, permission.EventID)
		u.dispatch(u.refresh)
	})
	hint := widget.NewLabel("Automatically allow matching requests in this directory. * matches any text; \\* is a literal *. Edit the command pattern before saving.")
	hint.Wrapping = fyne.TextWrapWord
	return []fyne.CanvasObject{hint, widget.NewForm(widget.NewFormItem("Directory", directoryEntry), widget.NewFormItem("Command or tool", entry)), container.NewHBox(save, cancel)}
}

func (u *UI) updateButtons() {
	u.mu.Lock()
	pending, active, started := u.pendingPrompt != "", u.activePrompt != "", u.started
	u.mu.Unlock()
	u.sendButton.Disable()
	if started && !pending && strings.TrimSpace(u.model.Draft()) != "" {
		u.sendButton.Enable()
	}
	if started && active {
		u.cancelButton.Enable()
		u.cancelButton.Show()
	} else {
		u.cancelButton.Disable()
		u.cancelButton.Hide()
	}
}

func (u *UI) setConnection(text string) { u.dispatch(func() { u.connection.SetText(text) }) }
func (u *UI) setStatus(text string)     { u.dispatch(func() { u.status.SetText(text) }) }

// Snapshot exposes the thread-safe model view for host integrations and tests.
func (u *UI) Snapshot() chat.Snapshot { return u.model.Snapshot() }

// ReportStatus lets a host surface a local worker failure in the conversation UI.
func (u *UI) ReportStatus(message string) { u.setStatus(message) }
