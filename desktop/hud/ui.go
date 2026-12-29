package hud

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image/color"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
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

	root       *fyne.Container
	transcript *fyne.Container
	scroll     *container.Scroll
	connection *widget.Label
	heading    *widget.Label
	composer   *conversationComposer
	// header holds the identity, the connection state and the expand toggle. It
	// is laid out again whenever one of them changes size.
	header                  *fyne.Container
	identity                *fyne.Container
	expandToggle            *widget.Button
	sendButton              *widget.Button
	cancelButton            *widget.Button
	status                  *widget.Label
	toolButtons             map[string]*widget.Button
	systemButtons           map[string]*widget.Button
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
	notices        map[string]*notice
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
		model: config.Model, dispatch: dispatch, commandRetryDelay: 200 * time.Millisecond, pageEvents: conversationPageEvents, lines: chat.WindowLines, empty: config.Empty, rendered: map[string]renderedItem{}, toolButtons: map[string]*widget.Button{}, systemButtons: map[string]*widget.Button{}, permissionButtons: map[string]*widget.Button{}, permissionDetailButtons: map[string]*widget.Button{}, expandedPermissions: map[string]bool{},
		toolApprovalsPath: config.ToolApprovalsPath, toolApprovalDirectory: config.ToolApprovalDirectory, approvalRuleDrafts: map[string]approvalRuleDraft{},
		heading: selectableLabel(config.TaskTitle), connection: widget.NewLabel("Ready to connect"),
		transcript: container.New(layout.NewCustomPaddedVBoxLayout(10)), status: wrappedLabel(""),
	}
	if strings.TrimSpace(config.TaskTitle) == "" {
		u.heading.SetText(config.Project + " · " + shortID(config.ConversationID))
	}
	u.ctx, u.cancel = context.WithCancel(context.Background())
	u.notices = map[string]*notice{}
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
	u.sendButton = widget.NewButtonWithIcon("Send", theme.MailSendIcon(), u.Submit)
	u.sendButton.IconPlacement = widget.ButtonIconTrailingText
	u.cancelButton = widget.NewButton("Stop", u.CancelPrompt)
	u.sendButton.Importance = widget.HighImportance
	if u.empty == "" {
		u.empty = "No messages yet. Start with a prompt below."
	}
	u.scroll = container.NewVScroll(container.New(layout.NewCustomPaddedLayout(12, 12, 16, 16), u.transcript))
	u.connection.Importance = widget.LowImportance
	u.identity = container.NewStack(u.heading)
	u.expandToggle = widget.NewButton("Expand all", u.toggleAllBlocks)
	u.expandToggle.Hide()
	u.header = container.NewStack(canvas.NewRectangle(chatPanel), container.New(layout.NewCustomPaddedLayout(2, 2, 12, 8),
		container.NewBorder(nil, nil, nil, container.NewHBox(u.connection, container.NewCenter(u.expandToggle)), u.identity)))
	footer := container.NewVBox(u.status)
	if !config.ReadOnly {
		footer.Add(u.composerBox())
	}
	u.root = container.NewBorder(container.NewVBox(u.header, widget.NewSeparator()),
		container.New(layout.NewCustomPaddedLayout(0, 10, 12, 12), footer), nil, nil,
		container.NewStack(canvas.NewRectangle(chatBackground), u.scroll))
	u.refresh()
	u.updateButtons()
	return u, nil
}

// composerBox is the bordered composer: the message entry above the key hint
// and the Stop and Send buttons.
func (u *UI) composerBox() fyne.CanvasObject {
	surface := chatSurface(chatCard, chatBorder, 8)
	u.composer.onFocus = func(focused bool) {
		surface.StrokeColor = chatBorder
		if focused {
			surface.StrokeColor = tint(chatCyan, 153)
		}
		surface.Refresh()
	}
	u.composer.SetMinRowsVisible(2)
	current := fyne.CurrentApp().Settings().Theme()
	hint := container.New(layout.NewCustomPaddedHBoxLayout(8),
		container.NewCenter(chatChip(nil, "Enter to send", chatMuted, chatPanel, chatBorder)),
		container.NewCenter(chatText("Shift+Enter for newline", 11, chatDim, fyne.TextStyle{})))
	actions := container.NewThemeOverride(container.NewHBox(u.cancelButton, u.sendButton), toolbarTheme{Theme: current})
	return container.NewStack(surface, container.New(layout.NewCustomPaddedLayout(4, 6, 6, 8),
		container.NewBorder(nil, container.NewBorder(nil, nil, container.New(layout.NewCustomPaddedLayout(0, 0, 6, 0), hint), actions), nil, nil,
			container.NewThemeOverride(u.composer, composerTheme{Theme: current}))))
}

// setIdentity replaces the heading with the host's description of the agent
// this conversation belongs to.
func (u *UI) setIdentity(identity fyne.CanvasObject) {
	u.identity.Objects = []fyne.CanvasObject{identity}
	u.header.Refresh()
}

// toggleAllBlocks expands every loaded tool call and system block, or
// collapses them when all are already expanded.
func (u *UI) toggleAllBlocks() {
	u.model.ExpandAll(u.expandToggle.Text == "Expand all")
	u.refreshTranscript()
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
	u.launch(u.watchNotices)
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
	// onFocus lets the surrounding composer surface show the focus.
	onFocus func(focused bool)
}

func (e *conversationComposer) FocusGained() {
	e.Entry.FocusGained()
	if e.onFocus != nil {
		e.onFocus(true)
	}
}

func (e *conversationComposer) FocusLost() {
	e.Entry.FocusLost()
	if e.onFocus != nil {
		e.onFocus(false)
	}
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
	button *widget.Button
}

type itemKey struct {
	role, text, title, command, status, author string
	expanded, amux                             bool
	details, input                             int
	// steps, notes, failed and current describe a system block. current marks a
	// failure that is still the newest item.
	steps, notes    string
	failed, current bool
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
	// Dismiss before selecting the line window so old notices cannot crowd
	// messages out of the transcript after they disappear.
	snapshot, _ := u.model.Tail(math.MaxInt)
	visible := snapshot.Items[:0]
	loadedNotices := make(map[string]*notice)
	now := time.Now()
	for _, item := range snapshot.Items {
		if item.Kind == "system" {
			n := u.notices[item.ID]
			if n == nil {
				n = &notice{}
			}
			loadedNotices[item.ID] = n
			if n.update(item, now) {
				continue
			}
		}
		visible = append(visible, item)
	}
	u.notices = loadedNotices
	window := chat.TailLines(visible, u.lines)
	snapshot.Items = window.Items
	more := window.More
	u.toolButtons = map[string]*widget.Button{}
	u.systemButtons = map[string]*widget.Button{}
	u.permissionButtons = map[string]*widget.Button{}
	u.permissionDetailButtons = map[string]*widget.Button{}
	rendered := make(map[string]renderedItem, len(snapshot.Items))
	objects := make([]fyne.CanvasObject, 0, len(snapshot.Items)+len(snapshot.Permissions)+2)
	if more || u.model.First() > 1 {
		objects = append(objects, widget.NewButton("Read more", u.readMore))
	}
	for i, item := range snapshot.Items {
		id := item.Kind + "\x00" + item.ID
		key := itemKey{role: item.Role, text: item.Text, title: item.Title, command: item.Command, status: item.Status, expanded: item.Expanded, amux: item.Amux, details: len(item.Details), input: len(item.Input),
			steps: strings.Join(item.Steps, "\n"), notes: strings.Join(item.Notes, "\n"), failed: item.Failed, current: item.Failed && i == len(snapshot.Items)-1}
		if item.Author != nil {
			key.author = item.Author.DisplayName
		}
		entry, cached := u.rendered[id]
		if _, repeated := rendered[id]; !cached || repeated || entry.key != key {
			entry = renderedItem{key: key, object: u.renderItem(item, key.current)}
			switch item.Kind {
			case "tool":
				entry.button = u.toolButtons[item.ToolCallID]
			case "system":
				entry.button = u.systemButtons[item.ID]
			}
		}
		if _, repeated := rendered[id]; !repeated {
			rendered[id] = entry
		}
		switch {
		case entry.button == nil:
		case item.Kind == "tool":
			u.toolButtons[item.ToolCallID] = entry.button
		case item.Kind == "system":
			u.systemButtons[item.ID] = entry.button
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
	total, expanded := 0, 0
	for _, item := range visible {
		if item.Kind == "tool" || item.Kind == "system" {
			total++
			if item.Expanded {
				expanded++
			}
		}
	}
	caption := "Expand all"
	if total > 0 && expanded == total {
		caption = "Collapse all"
	}
	if u.expandToggle.Text != caption || u.expandToggle.Visible() != (total > 0) {
		u.expandToggle.Text = caption
		u.expandToggle.Hidden = total == 0
		u.header.Refresh()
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
	dismissed := 0
	for _, n := range u.notices {
		if n.dismissed {
			dismissed++
		}
	}
	if u.total-dismissed >= u.lines || u.model.First() <= 1 {
		u.refreshTranscript()
		u.scroll.ScrollToTop()
		return
	}
	u.loadingOlder = true
	// The model pages by retained lines, including dismissed notices.
	lines := u.lines + dismissed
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

// renderItem draws one transcript item. current marks a failure that is still
// the newest item, which stands out while it stays collapsed.
func (u *UI) renderItem(item chat.Item, current bool) fyne.CanvasObject {
	switch item.Kind {
	case "tool":
		return u.renderTool(item)
	case "system":
		return u.renderSystem(item, current)
	default:
		if strings.TrimSpace(item.Text) == "" {
			return nil
		}
		return renderMessage(item)
	}
}

// renderMessage draws a message card: the user's own messages tinted and
// indented, an agent's led by its provider icon and name.
func renderMessage(item chat.Item) fyne.CanvasObject {
	header := container.New(layout.NewCustomPaddedHBoxLayout(8))
	fill, stroke := color.Color(chatCard), color.Color(chatBorder)
	var indent float32
	if item.Role == "user" {
		header.Add(chatText("You", 11, chatCyanText, fyne.TextStyle{Bold: true}))
		fill, stroke, indent = tint(chatCyan, 26), tint(chatCyan, 64), 64
	} else {
		name, provider := "Assistant", ""
		if item.Role != "" {
			name = strings.ToUpper(item.Role[:1]) + item.Role[1:]
		}
		if item.Author != nil {
			provider = item.Author.Origin.Provider
			if item.Role == "assistant" && item.Author.DisplayName != "" {
				name = item.Author.DisplayName
			}
		}
		if provider != "" {
			header.Add(container.NewCenter(chatIcon(providerIcon(provider), 16)))
		}
		header.Add(container.NewCenter(chatText(name, 12, chatBright, fyne.TextStyle{Bold: true})))
		if provider != "" {
			header.Add(container.NewCenter(chatChip(nil, providerConversationLabel(provider), chatMuted, chatBackground, chatBorder)))
		}
	}
	var body fyne.CanvasObject
	switch {
	case item.Kind == "reasoning":
		label := wrappedLabel(item.Text)
		label.TextStyle = fyne.TextStyle{Italic: true}
		body = label
		header.Add(container.NewCenter(chatText("reasoning", 10, chatDim, fyne.TextStyle{Monospace: true})))
	case item.Role == "user":
		body = wrappedLabel(item.Text)
	default:
		// Agents answer in GitHub-flavoured Markdown. Formatted text cannot be
		// selected, so the card offers the source text for the clipboard.
		body = markdownText(item.Text)
		text := item.Text
		copySource := widget.NewButtonWithIcon("", theme.ContentCopyIcon(), func() {
			if app := fyne.CurrentApp(); app != nil {
				app.Clipboard().SetContent(text)
			}
		})
		copySource.Importance = widget.LowImportance
		header.Add(layout.NewSpacer())
		header.Add(copySource)
	}
	// The label pads its text, so the header is inset to line up with it.
	content := container.New(layout.NewCustomPaddedVBoxLayout(2), container.New(layout.NewCustomPaddedLayout(0, 0, 6, 0), header), body)
	if item.Status != "" {
		status := wrappedLabel(item.Status)
		status.Importance = widget.LowImportance
		content.Add(status)
	}
	card := container.NewStack(chatSurface(fill, stroke, 8), container.New(layout.NewCustomPaddedLayout(8, 6, 8, 8), content))
	if indent > 0 {
		return container.New(layout.NewCustomPaddedLayout(0, 0, indent, 0), card)
	}
	return card
}

// toolSummary names a tool call and gives the one line that describes it: the
// shell command, or else the arguments it was called with.
func toolSummary(item chat.Item) (name, summary string) {
	name, summary = item.Title, item.Command
	if name == "" {
		name = "Tool call"
	}
	if summary == "" && string(item.Input) != "{}" {
		summary = string(item.Input)
	}
	if name == summary {
		// Codex titles a command execution with the command itself.
		name = "shell"
	}
	return name, toolPreview(summary)
}

func prettyJSON(raw json.RawMessage) string {
	var value any
	if json.Unmarshal(raw, &value) == nil {
		if pretty, err := json.MarshalIndent(value, "", "  "); err == nil {
			return string(pretty)
		}
	}
	return string(raw)
}

// codeBlock is a titled, inset block of selectable monospace text.
func codeBlock(title, text string) fyne.CanvasObject {
	code := wrappedLabel(text)
	code.TextStyle = fyne.TextStyle{Monospace: true}
	return container.New(layout.NewCustomPaddedVBoxLayout(3),
		chatText(title, 10, chatMuted, fyne.TextStyle{Monospace: true}),
		container.NewStack(chatSurface(chatInset, chatBorder, 4), code))
}

// blockStyle is the accent of a collapsible block: its colours, its badge and
// the theme colour of its chevron.
type blockStyle struct {
	accent, text color.NRGBA
	badge        string
	icon         fyne.ThemeColorName
}

var (
	amuxToolStyle     = blockStyle{chatEmerald, chatEmeraldText, "MCP", theme.ColorNameSuccess}
	externalToolStyle = blockStyle{chatOrange, chatOrangeText, "EXT", theme.ColorNameWarning}
	systemStyle       = blockStyle{chatSlate, chatSlateText, "SYS", theme.ColorNamePlaceHolder}
	errorStyle        = blockStyle{chatRose, chatRoseText, "ERR", theme.ColorNameError}
)

// renderBlock draws a block that is collapsed to one line until opened: a
// badge, an optional name, a one-line summary and a status. A prominent block
// has a heavier border and a stronger fill. The drawer is the expanded body.
func renderBlock(style blockStyle, name, summary, status string, expanded, prominent bool, toggle func(), drawer fyne.CanvasObject, hover func(bool)) (fyne.CanvasObject, *widget.Button) {
	caption, chevron, fill, stroke := "Inspect", theme.NavigateNextIcon(), tint(style.accent, 17), tint(style.accent, 74)
	if expanded {
		caption, chevron, fill, stroke = "Hide", theme.MenuDropDownIcon(), tint(style.accent, 22), tint(style.accent, 130)
	}
	surface := chatSurface(fill, stroke, 6)
	if prominent {
		surface.FillColor, surface.StrokeColor, surface.StrokeWidth = tint(style.accent, 40), tint(style.accent, 220), 2
	}
	hoverButton := &noticeButton{Button: widget.Button{Text: caption, OnTapped: toggle}, onHover: hover}
	hoverButton.ExtendBaseWidget(hoverButton)
	button := &hoverButton.Button
	button.Importance = widget.LowImportance
	preview := widget.NewLabel(summary)
	preview.Truncation = fyne.TextTruncateEllipsis
	preview.TextStyle = fyne.TextStyle{Monospace: true}
	lead := container.New(layout.NewCustomPaddedHBoxLayout(8),
		container.NewCenter(chatIcon(theme.NewColoredResource(chevron, style.icon), 14)),
		container.NewCenter(chatChip(nil, style.badge, style.text, tint(style.accent, 38), tint(style.accent, 90))))
	if name != "" {
		lead.Add(container.NewCenter(chatText(shorten(name, 48), 12, style.text, fyne.TextStyle{Monospace: true})))
	}
	trail := container.New(layout.NewCustomPaddedHBoxLayout(4))
	if status != "" {
		trail.Add(container.NewCenter(chatText(status, 11, style.text, fyne.TextStyle{Monospace: true})))
	}
	trail.Add(hoverButton)
	row := newTapSurface(canvas.NewRectangle(color.Transparent),
		container.New(layout.NewCustomPaddedLayout(0, 0, 8, 4), container.NewBorder(nil, nil, lead, trail, preview)), toggle)
	block := container.New(layout.NewCustomPaddedVBoxLayout(0), row)
	if expanded {
		block.Add(container.New(layout.NewCustomPaddedLayout(2, 10, 12, 12), drawer))
	}
	return container.NewStack(surface, block), button
}

// renderTool draws a tool call as a block: emerald for the amux MCP server's
// tools, orange for every other tool.
func (u *UI) renderTool(item chat.Item) fyne.CanvasObject {
	style := externalToolStyle
	if item.Amux {
		style = amuxToolStyle
	}
	drawer := container.New(layout.NewCustomPaddedVBoxLayout(8))
	if item.Expanded {
		if input := item.Command; input != "" {
			drawer.Add(codeBlock("COMMAND", input))
		} else if len(item.Input) > 0 {
			drawer.Add(codeBlock("INPUT / ARGUMENTS", prettyJSON(item.Input)))
		}
		if item.Text != "" {
			drawer.Add(codeBlock("RESULT / OUTPUT", item.Text))
		}
		detail := wrappedLabel(prettyJSON(item.Details))
		detail.TextStyle = fyne.TextStyle{Monospace: true}
		drawer.Add(widget.NewAccordion(widget.NewAccordionItem("Provider details", detail)))
	}
	name, summary := toolSummary(item)
	block, button := renderBlock(style, name, summary, item.Status, item.Expanded, false, func() {
		_ = u.model.SetExpanded(item.ToolCallID, !item.Expanded)
		u.dispatch(u.refreshTranscript)
	}, drawer, nil)
	u.toolButtons[item.ToolCallID] = button
	return block
}

// renderSystem draws grouped lifecycle events as a block: slate for normal
// steps, rose for a failure. Its drawer lists the steps of the latest attempt,
// the full error and the retry delays announced so far.
func (u *UI) renderSystem(item chat.Item, current bool) fyne.CanvasObject {
	n := u.notices[item.ID]
	if n == nil {
		n = &notice{}
		u.notices[item.ID] = n
	}
	style := systemStyle
	if item.Failed {
		style = errorStyle
	}
	drawer := container.New(layout.NewCustomPaddedVBoxLayout(8))
	if item.Expanded {
		if len(item.Steps) > 0 {
			drawer.Add(codeBlock("STEPS", strings.Join(item.Steps, "\n")))
		}
		if item.Text != "" {
			drawer.Add(codeBlock("ERROR", item.Text))
		}
		if len(item.Notes) > 0 {
			drawer.Add(codeBlock("RETRIES", strings.Join(item.Notes, "\n")))
		}
	}
	block, button := renderBlock(style, "", item.Title, item.Status, item.Expanded, current, func() {
		u.model.SetSystemExpanded(item.ID, !item.Expanded)
		u.dispatch(u.refreshTranscript)
	}, drawer, n.hover)
	u.systemButtons[item.ID] = button
	n.overlay = canvas.NewRectangle(color.Transparent)
	surface := &noticeSurface{content: block, notice: n}
	surface.ExtendBaseWidget(surface)
	return surface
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
	heading := container.New(layout.NewCustomPaddedLayout(0, 0, 6, 0), chatText("PERMISSION REQUIRED", 10, chatAmber, fyne.TextStyle{Monospace: true}))
	content = append([]fyne.CanvasObject{heading, wrappedLabel(title)}, content...)
	return container.NewStack(chatSurface(tint(chatAmber, 18), tint(chatAmber, 90), 8), container.New(layout.NewCustomPaddedLayout(8, 8, 8, 8), container.NewVBox(content...)))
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

func (u *UI) setConnection(text string) {
	u.dispatch(func() {
		u.connection.SetText(text)
		u.header.Refresh()
	})
}
func (u *UI) setStatus(text string) { u.dispatch(func() { u.status.SetText(text) }) }

// Snapshot exposes the thread-safe model view for host integrations and tests.
func (u *UI) Snapshot() chat.Snapshot { return u.model.Snapshot() }

// ReportStatus lets a host surface a local worker failure in the conversation UI.
func (u *UI) ReportStatus(message string) { u.setStatus(message) }
