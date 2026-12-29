// Package chat projects persisted provider events into a UI-ready transcript.
package chat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/conversation"
	"github.com/nitecon/amux/worker/identity/agent"
)

var (
	ErrSequenceGap = errors.New("conversation event sequence gap")
	ErrConflict    = errors.New("conflicting conversation event replay")
)

type Snapshot struct {
	Sequence    int64
	Items       []Item
	Permissions []Permission
	Draft       string
}

type Item struct {
	ID         string
	Kind       string
	Role       string
	Text       string
	Title      string
	Command    string
	Status     string
	ToolCallID string
	Expanded   bool
	// Amux marks a call to a tool of the amux MCP server.
	Amux bool
	// Input is the arguments a tool was called with, when the provider reports them.
	Input   json.RawMessage
	Details json.RawMessage
	Author  *agent.Attribution
	// Failed, Steps and Notes describe a "system" block, which Group builds from
	// lifecycle and error items: whether it reports a failure, the steps of its
	// latest attempt and the distinct retry delays it announced. Title is its
	// one-line summary, Status the count beside it and Text the full error.
	Failed bool
	Steps  []string
	Notes  []string
	// Resolved marks a failure followed by recovery of the same lifecycle.
	Resolved bool
	// LastEventID changes when a grouped notice receives another event.
	LastEventID string
}

type Permission struct {
	EventID    string
	RequestID  string
	ToolCallID string
	Title      string
	Options    []conversation.PermissionOption
	Details    json.RawMessage
}

type Model struct {
	mu             sync.Mutex
	sequence       int64
	conversationID string
	sessionID      string
	items          []Item
	permissions    []Permission
	draft          string
	bySequence     map[int64]storage.ConversationEvent
	byID           map[string]int64
	itemByID       map[string]int
	expanded       map[string]bool
	pendingUser    map[string][]int
	hasAnonymous   bool
	anonymousKey   string
	anonymousIdx   int
	// permissionsCleared is the sequence at which ClearPermissions last ran.
	permissionsCleared int64
}

func New() *Model {
	return &Model{bySequence: map[int64]storage.ConversationEvent{}, byID: map[string]int64{}, itemByID: map[string]int{}, expanded: map[string]bool{}, pendingUser: map[string][]int{}}
}

func (m *Model) Apply(e storage.ConversationEvent) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.apply(e)
}

func (m *Model) apply(e storage.ConversationEvent) error {
	if e.Sequence < 1 || e.ID == "" {
		return fmt.Errorf("invalid conversation event identity")
	}
	if e.ConversationID == "" || (e.Event.SessionID == "" && !conversation.IsWorkerLifecycle(e.Event)) {
		return fmt.Errorf("conversation event has no conversation or native session identity")
	}
	if m.conversationID != "" && e.ConversationID != m.conversationID {
		return ErrConflict
	}
	if e.Sequence <= m.sequence {
		prior, ok := m.bySequence[e.Sequence]
		if !ok || prior.ID != e.ID || prior.ConversationID != e.ConversationID || !sameEvent(prior.Event, e.Event) || !sameAuthor(prior.Author, e.Author) {
			return ErrConflict
		}
		return nil
	}
	if e.Sequence != m.sequence+1 {
		return fmt.Errorf("%w: have %d, received %d", ErrSequenceGap, m.sequence, e.Sequence)
	}
	if _, exists := m.byID[e.ID]; exists {
		return ErrConflict
	}
	// Validate and reduce before committing the replay cursor so a malformed
	// event can be retried after its source is corrected.
	if e.Author != nil {
		author := *e.Author
		e.Author = &author
	}
	if err := m.reduce(e); err != nil {
		return err
	}
	if m.conversationID == "" {
		m.conversationID = e.ConversationID
	}
	if m.sessionID == "" && e.Event.SessionID != "" {
		m.sessionID = e.Event.SessionID
	}
	e.Event = cloneEvent(e.Event)
	m.bySequence[e.Sequence] = e
	m.byID[e.ID] = e.Sequence
	m.sequence = e.Sequence
	if e.Sequence == m.permissionsCleared {
		// Reducing loaded events again must not revive approvals that a live
		// owner frame already dropped.
		m.permissions = nil
	}
	return nil
}

func (m *Model) ResetTranscript() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.permissionsCleared = 0
	clear(m.expanded)
	_ = m.rebuild(nil)
}

// rebuild reduces events, a contiguous run, in place of the loaded transcript.
func (m *Model) rebuild(events []storage.ConversationEvent) error {
	m.sequence, m.conversationID, m.sessionID = 0, "", ""
	m.items, m.permissions = nil, nil
	m.hasAnonymous = false
	clear(m.bySequence)
	clear(m.byID)
	clear(m.itemByID)
	clear(m.pendingUser)
	if len(events) > 0 {
		m.sequence = events[0].Sequence - 1
	}
	for _, event := range events {
		if err := m.apply(event); err != nil {
			return err
		}
	}
	return nil
}

// loaded returns the retained events in sequence order.
func (m *Model) loaded() []storage.ConversationEvent {
	events := make([]storage.ConversationEvent, 0, len(m.bySequence))
	for sequence := m.first(); len(events) < len(m.bySequence); sequence++ {
		events = append(events, m.bySequence[sequence])
	}
	return events
}

// First is the earliest loaded sequence, or 0 when nothing is loaded. A
// transcript opened at its tail starts above 1 until older pages are prepended.
func (m *Model) First() int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.first()
}

func (m *Model) first() int64 {
	if len(m.bySequence) == 0 {
		return 0
	}
	return m.sequence - int64(len(m.bySequence)) + 1
}

// Prepend places older events in front of the loaded transcript and reduces
// the whole loaded run again. Events are stored one per streaming delta, so a
// page may begin inside a message or tool call; reducing from the new earliest
// event joins those halves. An empty model accepts a run that starts at any
// sequence, which is how a transcript opens at its tail.
func (m *Model) Prepend(older []storage.ConversationEvent) error {
	if len(older) == 0 {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if older[0].Sequence < 1 {
		return fmt.Errorf("invalid conversation event identity")
	}
	current := m.loaded()
	if err := m.rebuild(append(append([]storage.ConversationEvent(nil), older...), current...)); err != nil {
		_ = m.rebuild(current)
		return err
	}
	return nil
}

// Page returns the events immediately before a sequence, in ascending order.
type Page func(ctx context.Context, before int64) ([]storage.ConversationEvent, error)

// olderPages bounds one LoadOlder call, so a very long turn cannot pull an
// entire transcript.
const olderPages = 8

// LoadOlder pages backwards until the loaded transcript holds at least lines
// lines of text or reaches its first event. An empty model starts at the
// watermark. Each prepended run starts where a turn does when one is found
// within the bound, so the reduced items are whole; otherwise it starts
// mid-turn and a later call completes it.
func (m *Model) LoadOlder(ctx context.Context, watermark int64, lines int, page Page) error {
	var held []storage.ConversationEvent
	for i := 0; i < olderPages; i++ {
		m.mu.Lock()
		before, have := m.first(), Lines(Group(m.items))
		m.mu.Unlock()
		if before == 0 {
			before = watermark + 1
		}
		if len(held) > 0 {
			before = held[0].Sequence
		} else if have >= lines {
			break
		}
		if before <= 1 {
			break
		}
		events, err := page(ctx, before)
		if err != nil {
			return err
		}
		if len(events) == 0 {
			break
		}
		held = append(events, held...)
		start := slices.IndexFunc(held, func(e storage.ConversationEvent) bool {
			return e.Sequence == 1 || e.Event.Kind == "turn_started" || e.Event.Kind == "user_message"
		})
		if start < 0 {
			continue
		}
		if err := m.Prepend(held[start:]); err != nil {
			return err
		}
		held = nil
	}
	return m.Prepend(held)
}

// Snapshot copies the loaded transcript.
func (m *Model) Snapshot() Snapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.snapshot(m.items)
}

// Tail copies only the newest items that fit a budget of lines, with lifecycle
// and error items grouped into system blocks, and reports whether loaded text
// remains above them.
func (m *Model) Tail(lines int) (Snapshot, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	window := TailLines(Group(m.items), lines)
	return m.snapshot(window.Items), window.More
}

// Lines counts the lines of text in the loaded transcript as Tail shows it.
func (m *Model) Lines() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return Lines(Group(m.items))
}

func (m *Model) snapshot(items []Item) Snapshot {
	s := Snapshot{Sequence: m.sequence, Draft: m.draft, Items: make([]Item, len(items)), Permissions: make([]Permission, len(m.permissions))}
	for i, item := range items {
		s.Items[i] = item
		s.Items[i].Details = append(json.RawMessage(nil), item.Details...)
		s.Items[i].Input = cloneRaw(item.Input)
		s.Items[i].Expanded = m.expanded[blockKey(item)]
		if item.Author != nil {
			author := *item.Author
			s.Items[i].Author = &author
		}
	}
	for i, permission := range m.permissions {
		s.Permissions[i] = permission
		s.Permissions[i].Options = append([]conversation.PermissionOption(nil), permission.Options...)
		s.Permissions[i].Details = cloneRaw(permission.Details)
	}
	return s
}

func (m *Model) Draft() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.draft
}

func (m *Model) Sequence() int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sequence
}

func (m *Model) SetExpanded(toolID string, expanded bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	index, ok := m.itemByID["tool:"+toolID]
	if toolID == "" || !ok || m.items[index].Kind != "tool" {
		return fmt.Errorf("unknown tool call %q", toolID)
	}
	m.expanded[toolID] = expanded
	return nil
}

// SetSystemExpanded expands or collapses the system block with an ID.
func (m *Model) SetSystemExpanded(id string, expanded bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.expanded[blockKey(Item{Kind: "system", ID: id})] = expanded
}

// blockKey is the key a collapsible item keeps its expanded state under, or ""
// for an item that does not collapse.
func blockKey(item Item) string {
	switch item.Kind {
	case "tool":
		return item.ToolCallID
	case "system":
		return "system\x00" + item.ID
	}
	return ""
}

// ExpandAll expands or collapses every loaded tool call and system block.
func (m *Model) ExpandAll(expanded bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, item := range Group(m.items) {
		if key := blockKey(item); key != "" {
			m.expanded[key] = expanded
		}
	}
}

// Blocks counts the loaded tool calls and system blocks, and how many of them
// are expanded.
func (m *Model) Blocks() (total, expanded int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, item := range Group(m.items) {
		key := blockKey(item)
		if key == "" {
			continue
		}
		total++
		if m.expanded[key] {
			expanded++
		}
	}
	return total, expanded
}

func (m *Model) SetDraft(text string) {
	m.mu.Lock()
	m.draft = text
	m.mu.Unlock()
}

// ClearPermissions drops pending approvals for a live owner-frame transition.
// It does not advance the durable event sequence.
func (m *Model) ClearPermissions() {
	m.mu.Lock()
	m.permissions = nil
	m.permissionsCleared = m.sequence
	m.mu.Unlock()
}

func (m *Model) reduce(e storage.ConversationEvent) error {
	if m.sessionID != "" && m.sessionID != e.Event.SessionID {
		if e.Event.MessageID != "" {
			e.Event.MessageID = e.Event.SessionID + "\x00" + e.Event.MessageID
		}
		if e.Event.ToolCallID != "" {
			e.Event.ToolCallID = e.Event.SessionID + "\x00" + e.Event.ToolCallID
		}
		if e.Event.RequestID != "" {
			e.Event.RequestID = e.Event.SessionID + "\x00" + e.Event.RequestID
		}
	}
	ev := e.Event
	if conversation.IsWorkerLifecycle(ev) && (ev.Status == "worker_failed" || ev.Status == "worker_stopped") {
		m.permissions = nil
	}
	if ev.Kind == "permission" {
		if ev.RequestID == "" {
			return fmt.Errorf("permission event has no request ID")
		}
		for _, p := range m.permissions {
			if p.EventID == e.ID || p.RequestID == ev.RequestID {
				return fmt.Errorf("%w: duplicate pending permission", ErrConflict)
			}
		}
	}
	switch ev.Kind {
	case "tool_call", "tool_update", "tool_output_delta":
		if ev.ToolCallID == "" {
			return fmt.Errorf("tool event has no call ID")
		}
	}
	anonymousKey := anonymousDeltaKey(ev)
	if anonymousKey == "" || !m.hasAnonymous || m.anonymousKey != anonymousKey {
		m.hasAnonymous = false
	}
	switch ev.Kind {
	case "user_message", "user_delta", "user_snapshot", "text_delta", "message_snapshot", "reasoning_delta", "reasoning_snapshot", "content":
		return m.reduceMessage(e)
	case "tool_call", "tool_update", "tool_output_delta":
		return m.reduceTool(e)
	case "permission":
		m.permissions = append(m.permissions, Permission{EventID: e.ID, RequestID: ev.RequestID, ToolCallID: ev.ToolCallID, Title: ev.Title, Options: append([]conversation.PermissionOption(nil), ev.Options...), Details: cloneRaw(ev.Data)})
	case "permission_resolved":
		m.retirePermission(ev.RequestID)
	case "turn_completed", "owner_handoff":
		m.permissions = nil
	case "state", "session_ready", "turn_started", "unsupported_request":
		m.appendStandalone(e, "state", "")
	case "local_error":
		m.appendStandalone(e, "error", "")
	default:
		// Unknown provider-neutral events remain inspectable without blocking replay.
		m.appendStandalone(e, "state", "")
	}
	return nil
}

func (m *Model) reduceMessage(e storage.ConversationEvent) error {
	ev := e.Event
	role, kind := "assistant", "message"
	if strings.HasPrefix(ev.Kind, "user_") {
		role = "user"
	}
	if strings.HasPrefix(ev.Kind, "reasoning_") {
		kind = "reasoning"
	}
	if ev.Kind == "content" {
		kind = "content"
	}
	key := ev.MessageID
	if key != "" {
		key = role + ":" + key
	}
	index, found := -1, false
	if key != "" {
		index, found = m.itemByID[key]
	} else if anonymousDeltaKey(ev) != "" && m.hasAnonymous {
		index, found = m.anonymousIdx, true
	}
	// Worker echoes use a generated ID while providers may later snapshot the
	// same user prompt under a native ID. Consume only an unmatched worker echo,
	// so identical prompts in later turns remain distinct transcript items.
	if !found && ev.Kind == "user_snapshot" {
		pendingKey := ev.SessionID + "\x00" + ev.Text
		pending := m.pendingUser[pendingKey]
		if len(pending) > 0 {
			index, found = pending[0], true
			if len(pending) == 1 {
				delete(m.pendingUser, pendingKey)
			} else {
				m.pendingUser[pendingKey] = pending[1:]
			}
		}
	}
	if !found {
		id := key
		if id == "" {
			id = fmt.Sprintf("%s:%d", role, e.Sequence)
		}
		index = len(m.items)
		m.items = append(m.items, Item{ID: id, Kind: kind, Role: role})
		if key != "" {
			m.itemByID[key] = index
		}
		if ev.Kind == "user_message" {
			pendingKey := ev.SessionID + "\x00" + ev.Text
			m.pendingUser[pendingKey] = append(m.pendingUser[pendingKey], index)
		}
	}
	if anonymousKey := anonymousDeltaKey(ev); anonymousKey != "" {
		m.hasAnonymous = true
		m.anonymousKey = anonymousKey
		m.anonymousIdx = index
	}
	item := &m.items[index]
	if item.Author == nil {
		item.Author = e.Author
	}
	if item.Kind != "tool" {
		item.Kind = kind
	}
	if item.Role == "" {
		item.Role = role
	}
	if item.Title == "" {
		item.Title = ev.Title
	}
	if ev.Status != "" {
		item.Status = ev.Status
	}
	switch ev.Kind {
	case "message_snapshot", "user_snapshot", "reasoning_snapshot":
		if !strings.HasPrefix(ev.Kind, "user_") || item.Text == "" {
			item.Text = reconcileSnapshot(item.Text, ev.Text)
		}
	case "content":
		item.Details = cloneRaw(ev.Data)
		item.Text = appendSnapshot(item.Text, ev.Text)
	default:
		item.Text += ev.Text
	}
	if len(ev.Data) > 0 && ev.Kind != "content" {
		item.Details = cloneRaw(ev.Data)
	}
	return nil
}

func (m *Model) reduceTool(e storage.ConversationEvent) error {
	ev := e.Event
	key := "tool:" + ev.ToolCallID
	index, ok := m.itemByID[key]
	if !ok {
		index = len(m.items)
		m.itemByID[key] = index
		m.items = append(m.items, Item{ID: ev.ToolCallID, Kind: "tool", ToolCallID: ev.ToolCallID})
	}
	item := &m.items[index]
	if item.Author == nil {
		item.Author = e.Author
	}
	if ev.Title != "" {
		item.Title = ev.Title
	}
	if ev.Kind == "tool_call" {
		nativeID := strings.TrimPrefix(ev.ToolCallID, ev.SessionID+"\x00")
		if command := toolCommand(ev.Data, nativeID); command != "" {
			item.Command = command
		}
		if input := toolInput(ev.Data, nativeID); len(input) > 0 {
			item.Input = input
		}
		if amuxTool(ev) {
			item.Amux = true
		}
	}
	if ev.Status != "" {
		item.Status = ev.Status
	}
	if ev.Kind == "tool_output_delta" {
		item.Text += ev.Text
	} else if ev.Kind == "tool_update" && item.Text == "" {
		// Claude's completed tool result is often a JSON string rather than an
		// output delta. Show its decoded text while retaining the original event.
		var output string
		if json.Unmarshal(ev.Data, &output) == nil {
			item.Text = output
		}
	}
	item.Details = appendToolDetail(item.Details, e)
	return nil
}

func toolCommand(data json.RawMessage, toolID string) string {
	var payload struct {
		Command  string `json:"command"`
		RawInput struct {
			Command string `json:"command"`
		} `json:"rawInput"`
		Item struct {
			Command string `json:"command"`
		} `json:"item"`
		Content []struct {
			Type  string `json:"type"`
			ID    string `json:"id"`
			Input struct {
				Command string `json:"command"`
			} `json:"input"`
		} `json:"content"`
	}
	if json.Unmarshal(data, &payload) != nil {
		return ""
	}
	if payload.Command != "" {
		return payload.Command
	}
	if payload.RawInput.Command != "" {
		return payload.RawInput.Command
	}
	if payload.Item.Command != "" {
		return payload.Item.Command
	}
	for _, block := range payload.Content {
		if block.Type == "tool_use" && block.ID == toolID {
			return block.Input.Command
		}
	}
	return ""
}

// toolInput finds the arguments of a tool call in the shapes the providers
// report: ACP "rawInput", a Codex item's "arguments" and a Claude "tool_use"
// content block.
func toolInput(data json.RawMessage, toolID string) json.RawMessage {
	var payload struct {
		RawInput json.RawMessage `json:"rawInput"`
		Item     struct {
			Arguments json.RawMessage `json:"arguments"`
		} `json:"item"`
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(data, &payload) != nil {
		return nil
	}
	if len(payload.RawInput) > 0 {
		return payload.RawInput
	}
	if len(payload.Item.Arguments) > 0 {
		return payload.Item.Arguments
	}
	var blocks []struct {
		Type  string          `json:"type"`
		ID    string          `json:"id"`
		Input json.RawMessage `json:"input"`
	}
	if json.Unmarshal(payload.Content, &blocks) != nil {
		return nil
	}
	for _, block := range blocks {
		if block.Type == "tool_use" && block.ID == toolID {
			return block.Input
		}
	}
	return nil
}

// amuxTool reports whether a tool call goes to the amux MCP server. Claude
// names such a tool "mcp__amux__<tool>" and Codex reports the server beside the
// tool. Every other call, shell and file edits included, is external.
func amuxTool(event conversation.Event) bool {
	if strings.HasPrefix(event.Title, "mcp__amux__") || strings.HasPrefix(event.Title, "amux_") {
		return true
	}
	var payload struct {
		Item struct {
			Server string `json:"server"`
		} `json:"item"`
	}
	return json.Unmarshal(event.Data, &payload) == nil && payload.Item.Server == "amux"
}

func anonymousDeltaKey(event conversation.Event) string {
	if event.MessageID != "" {
		return ""
	}
	switch event.Kind {
	case "text_delta":
		return event.SessionID + ":assistant:message"
	case "user_delta":
		return event.SessionID + ":user:message"
	case "reasoning_delta":
		return event.SessionID + ":assistant:reasoning"
	default:
		return ""
	}
}

func (m *Model) appendStandalone(e storage.ConversationEvent, kind, role string) {
	id := e.Event.MessageID
	if id == "" {
		id = e.ID
	}
	item := Item{ID: id, Kind: kind, Role: role, Text: e.Event.Text, Title: e.Event.Title, Status: e.Event.Status, ToolCallID: e.Event.ToolCallID, Details: cloneRaw(e.Event.Data)}
	m.itemByID[kind+":"+id] = len(m.items)
	m.items = append(m.items, item)
}

func (m *Model) retirePermission(requestID string) {
	if requestID == "" {
		m.permissions = nil
		return
	}
	for i := range m.permissions {
		if m.permissions[i].RequestID == requestID {
			m.permissions = append(m.permissions[:i], m.permissions[i+1:]...)
			return
		}
	}
}

func reconcileSnapshot(current, snapshot string) string {
	if current == "" || current == snapshot || strings.HasPrefix(snapshot, current) {
		return snapshot
	}
	if strings.HasPrefix(current, snapshot) {
		return current
	}
	return snapshot
}

func appendSnapshot(current, snapshot string) string {
	if strings.HasSuffix(current, snapshot) || strings.HasPrefix(snapshot, current) {
		return reconcileSnapshot(current, snapshot)
	}
	return current + snapshot
}

func appendToolDetail(existing json.RawMessage, e storage.ConversationEvent) json.RawMessage {
	detail, _ := json.Marshal(struct {
		Kind   string          `json:"kind"`
		Title  string          `json:"title,omitempty"`
		Status string          `json:"status,omitempty"`
		Text   string          `json:"text,omitempty"`
		Data   json.RawMessage `json:"data,omitempty"`
	}{e.Event.Kind, e.Event.Title, e.Event.Status, e.Event.Text, e.Event.Data})
	var details []json.RawMessage
	if json.Unmarshal(existing, &details) != nil || details == nil {
		details = []json.RawMessage{}
	}
	details = append(details, detail)
	out, _ := json.Marshal(details)
	return out
}

func sameAuthor(a, b *agent.Attribution) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func sameEvent(a, b conversation.Event) bool {
	ra, _ := json.Marshal(a)
	rb, _ := json.Marshal(b)
	return bytes.Equal(ra, rb)
}

func cloneRaw(raw json.RawMessage) json.RawMessage { return append(json.RawMessage(nil), raw...) }

func cloneEvent(event conversation.Event) conversation.Event {
	event.Data = cloneRaw(event.Data)
	event.Options = append([]conversation.PermissionOption(nil), event.Options...)
	return event
}
