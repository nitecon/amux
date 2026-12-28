package chat

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/conversation"
	"github.com/nitecon/amux/worker/identity/agent"
)

func loadFixture(t *testing.T, name string) []storage.ConversationEvent {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var events []storage.ConversationEvent
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		var event storage.ConversationEvent
		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
			t.Fatal(err)
		}
		events = append(events, event)
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	return events
}

func applyAll(t *testing.T, m *Model, events []storage.ConversationEvent) {
	t.Helper()
	for _, event := range events {
		if err := m.Apply(event); err != nil {
			t.Fatalf("Apply(%d): %v", event.Sequence, err)
		}
	}
}

func TestACPFixtureToolGroupAndPermissionResolution(t *testing.T) {
	events := loadFixture(t, "acp-events.jsonl")
	m := New()
	m.SetDraft("keep this draft")
	applyAll(t, m, events[:7])
	snapshot := m.Snapshot()
	if snapshot.Sequence != 7 || snapshot.Draft != "keep this draft" || len(snapshot.Items) != 3 {
		t.Fatalf("unexpected snapshot: %+v", snapshot)
	}
	tool := snapshot.Items[2]
	if tool.Kind != "tool" || tool.Expanded || tool.Text != "found files" || tool.Status != "completed" || tool.Title != "Inspect files" {
		t.Fatalf("unexpected tool item: %+v", tool)
	}
	var details []json.RawMessage
	if err := json.Unmarshal(tool.Details, &details); err != nil || len(details) != 3 {
		t.Fatalf("tool details not retained: %s (%v)", tool.Details, err)
	}
	if len(snapshot.Permissions) != 1 || len(snapshot.Permissions[0].Options) != 1 {
		t.Fatalf("permission options missing: %+v", snapshot.Permissions)
	}
	if err := m.SetExpanded("tool-1", true); err != nil {
		t.Fatal(err)
	}
	if err := m.Apply(events[7]); err != nil {
		t.Fatal(err)
	}
	snapshot = m.Snapshot()
	if len(snapshot.Permissions) != 0 || !snapshot.Items[2].Expanded || snapshot.Draft != "keep this draft" {
		t.Fatalf("resolution lost model state: %+v", snapshot)
	}
}

func TestCodexFixtureReconcileReplayAndCopyIsolation(t *testing.T) {
	events := loadFixture(t, "codex-events.jsonl")
	m := New()
	applyAll(t, m, events)
	for _, event := range events {
		if err := m.Apply(event); err != nil {
			t.Fatalf("exact replay of %d: %v", event.Sequence, err)
		}
	}
	snapshot := m.Snapshot()
	if len(snapshot.Items) != 4 {
		t.Fatalf("expected one user, assistant, reasoning, and tool item; got %+v", snapshot.Items)
	}
	if snapshot.Items[0].Role != "user" || snapshot.Items[0].Text != "Explain this change" {
		t.Fatalf("user echo was duplicated or lost: %+v", snapshot.Items[0])
	}
	if snapshot.Items[1].Text != "The change updates chat." || snapshot.Items[1].Status != "completed" {
		t.Fatalf("snapshot did not reconcile deltas: %+v", snapshot.Items[1])
	}
	if snapshot.Items[2].Kind != "reasoning" || snapshot.Items[2].Text != "Reviewing behavior" {
		t.Fatalf("reasoning was not projected: %+v", snapshot.Items[2])
	}
	if len(snapshot.Permissions) != 1 || len(snapshot.Permissions[0].Options) != 2 {
		t.Fatalf("Codex permission options missing: %+v", snapshot.Permissions)
	}
	snapshot.Items[3].Details[0] = 'x'
	snapshot.Permissions[0].Options[0].Name = "mutated"
	snapshot.Permissions[0].Details[0] = 'x'
	if got := m.Snapshot(); got.Items[3].Details[0] == 'x' || got.Permissions[0].Options[0].Name == "mutated" || got.Permissions[0].Details[0] == 'x' {
		t.Fatal("snapshot exposed mutable model buffers")
	}
}

func TestApplyRejectsGapAndConflictingDuplicate(t *testing.T) {
	events := loadFixture(t, "acp-events.jsonl")
	m := New()
	if err := m.Apply(events[1]); !errors.Is(err, ErrSequenceGap) {
		t.Fatalf("gap error = %v", err)
	}
	if err := m.Apply(events[0]); err != nil {
		t.Fatal(err)
	}
	conflict := events[0]
	conflict.Event.Text = "different"
	if err := m.Apply(conflict); !errors.Is(err, ErrConflict) {
		t.Fatalf("conflicting duplicate error = %v", err)
	}
	if m.Snapshot().Sequence != 1 {
		t.Fatal("conflicting replay advanced sequence")
	}
}

func TestRepeatedUserPromptsRemainDistinct(t *testing.T) {
	m := New()
	events := []storage.ConversationEvent{
		{ID: "worker-1", ConversationID: "conversation", Sequence: 1, Event: conversation.Event{Kind: "user_message", SessionID: "session", MessageID: "prompt-1", Text: "same prompt"}},
		{ID: "native-1", ConversationID: "conversation", Sequence: 2, Event: conversation.Event{Kind: "user_snapshot", SessionID: "session", MessageID: "native-prompt-1", Text: "same prompt"}},
		{ID: "worker-2", ConversationID: "conversation", Sequence: 3, Event: conversation.Event{Kind: "user_message", SessionID: "session", MessageID: "prompt-2", Text: "same prompt"}},
		{ID: "native-2", ConversationID: "conversation", Sequence: 4, Event: conversation.Event{Kind: "user_snapshot", SessionID: "session", MessageID: "native-prompt-2", Text: "same prompt"}},
	}
	applyAll(t, m, events)
	snapshot := m.Snapshot()
	if len(snapshot.Items) != 2 || snapshot.Items[0].Text != "same prompt" || snapshot.Items[1].Text != "same prompt" {
		t.Fatalf("repeated prompts were collapsed or echoed: %+v", snapshot.Items)
	}
}

func TestACPAnonymousDeltasGroupUntilBoundaries(t *testing.T) {
	events := loadFixture(t, "acp-anonymous-deltas.jsonl")
	m := New()
	applyAll(t, m, events)
	snapshot := m.Snapshot()
	if len(snapshot.Items) != 4 {
		t.Fatalf("expected two grouped answers, a tool, and the next-turn answer: %+v", snapshot.Items)
	}
	if snapshot.Items[0].Kind != "message" || snapshot.Items[0].Role != "assistant" || snapshot.Items[0].Text != "First answer" {
		t.Fatalf("first anonymous message was not grouped: %+v", snapshot.Items[0])
	}
	if snapshot.Items[1].Kind != "tool" || snapshot.Items[2].Text != "Second answer" || snapshot.Items[3].Text != "Next turn" {
		t.Fatalf("tool/turn boundaries did not split anonymous chunks: %+v", snapshot.Items)
	}
}

func TestApplyKeepsConversationAndAuthorAcrossProviderSessions(t *testing.T) {
	events := loadFixture(t, "acp-events.jsonl")
	m := New()
	if err := m.Apply(events[0]); err != nil {
		t.Fatal(err)
	}
	crossConversation := events[0]
	crossConversation.ConversationID = "other-conversation"
	if err := m.Apply(crossConversation); !errors.Is(err, ErrConflict) {
		t.Fatalf("cross-conversation replay was accepted: %v", err)
	}
	crossSession := events[1]
	crossSession.Event.SessionID = "other-session"
	crossSession.Author = &agent.Attribution{DisplayName: "Successor"}
	if err := m.Apply(crossSession); err != nil {
		t.Fatal(err)
	}
	if err := m.Apply(crossSession); err != nil {
		t.Fatalf("identical replay: %v", err)
	}
	crossSession.Author.DisplayName = "Other agent"
	if err := m.Apply(crossSession); !errors.Is(err, ErrConflict) {
		t.Fatalf("accepted changed historical author: %v", err)
	}
	snapshot := m.Snapshot()
	if snapshot.Sequence != 2 || len(snapshot.Items) != 2 || snapshot.Items[1].Author.DisplayName != "Successor" {
		t.Fatalf("successor history: %+v", snapshot)
	}
}

func TestClearPermissionsDoesNotAdvanceSequenceAndHandoffRetiresReplay(t *testing.T) {
	events := loadFixture(t, "acp-events.jsonl")
	m := New()
	applyAll(t, m, events[:7])
	sequence := m.Snapshot().Sequence
	m.ClearPermissions()
	if got := m.Snapshot(); got.Sequence != sequence || len(got.Permissions) != 0 {
		t.Fatalf("live permission clear changed durable state: %+v", got)
	}
	handoff := storage.ConversationEvent{ID: "handoff-1", ConversationID: "conversation", Sequence: 8, Event: conversation.Event{Kind: "owner_handoff", SessionID: "session"}}
	if err := m.Apply(handoff); err != nil {
		t.Fatal(err)
	}
	if got := m.Snapshot(); got.Sequence != 8 || len(got.Permissions) != 0 {
		t.Fatalf("durable handoff did not retire permissions: %+v", got)
	}
}

func TestWorkerLifecycleClearsPermissionsWithoutTreatingProviderRetryAsTerminal(t *testing.T) {
	for _, terminal := range []conversation.Event{
		{Kind: "local_error", Status: "worker_failed", Text: "checkout failed"},
		{Kind: "state", Status: "worker_stopped", Text: "worker stopped"},
	} {
		t.Run(terminal.Status, func(t *testing.T) {
			m := New()
			events := []conversation.Event{
				{Kind: "state", Status: "worker_starting", Text: "starting"},
				{Kind: "permission", SessionID: "native", RequestID: "request", Title: "allow"},
				{Kind: "local_error", SessionID: "native", Status: "retrying", Text: "provider retrying"},
				terminal,
			}
			for i, event := range events {
				if err := m.Apply(storage.ConversationEvent{ID: fmt.Sprintf("event-%d", i), ConversationID: "conversation", Sequence: int64(i + 1), Event: event}); err != nil {
					t.Fatal(err)
				}
				got := m.Snapshot()
				if i == 2 && len(got.Permissions) != 1 {
					t.Fatalf("provider retry cleared permission: %+v", got)
				}
				if i == 3 && (len(got.Permissions) != 0 || len(got.Items) == 0 || got.Items[len(got.Items)-1].Text != terminal.Text) {
					t.Fatalf("terminal lifecycle projection: %+v", got)
				}
			}
		})
	}
	m := New()
	if err := m.Apply(storage.ConversationEvent{ID: "invalid", ConversationID: "conversation", Sequence: 1, Event: conversation.Event{Kind: "local_error", Status: "retrying"}}); err == nil {
		t.Fatal("ordinary event without native session accepted")
	}
}

func TestSnapshotAndDraftSurviveReplayAndNewEvents(t *testing.T) {
	events := loadFixture(t, "codex-events.jsonl")
	m := New()
	applyAll(t, m, events[:7])
	if err := m.SetExpanded("item-1", true); err != nil {
		t.Fatal(err)
	}
	m.SetDraft("unsent")
	applyAll(t, m, events[7:])
	last := events[len(events)-1]
	const notice = "[amux notification] Post a progress update."
	notification := storage.ConversationEvent{
		ID: "notification", ConversationID: last.ConversationID, Sequence: last.Sequence + 1,
		Event: conversation.Event{Kind: "user_message", SessionID: last.Event.SessionID, MessageID: "notice", Text: notice},
	}
	events = append(events, notification)
	for _, event := range events {
		if err := m.Apply(event); err != nil {
			t.Fatal(err)
		}
	}
	snapshot := m.Snapshot()
	if !snapshot.Items[3].Expanded || snapshot.Draft != "unsent" {
		t.Fatalf("replay reset local UI state: %+v", snapshot)
	}
	notices := 0
	for _, item := range snapshot.Items {
		if item.Text == notice {
			notices++
		}
	}
	if notices != 1 {
		t.Errorf("notification count\n Recv: %d\n Want: 1", notices)
	}
	options := snapshot.Permissions[0].Options
	options[0] = conversation.PermissionOption{ID: "changed"}
	if m.Snapshot().Permissions[0].Options[0].ID != "accept" {
		t.Fatal("permission options share backing storage")
	}
}

// twoTurnTranscript stores one event per streaming delta, as the gateway does,
// so a page boundary can fall inside a message or a tool call.
func twoTurnTranscript() []storage.ConversationEvent {
	kinds := []conversation.Event{
		{Kind: "user_message", MessageID: "u1", Text: "first prompt"},
		{Kind: "turn_started"},
		{Kind: "text_delta", MessageID: "a1", Text: "one\n"},
		{Kind: "text_delta", MessageID: "a1", Text: "two\n"},
		{Kind: "text_delta", MessageID: "a1", Text: "three\n"},
		{Kind: "text_delta", MessageID: "a1", Text: "four"},
		{Kind: "tool_call", ToolCallID: "t1", Title: "Run tests", Status: "pending", Data: json.RawMessage(`{"command":"go test ./..."}`)},
		{Kind: "tool_output_delta", ToolCallID: "t1", Text: "ok storage\n"},
		{Kind: "tool_output_delta", ToolCallID: "t1", Text: "ok gateway\n"},
		{Kind: "tool_update", ToolCallID: "t1", Status: "completed"},
		{Kind: "text_delta", MessageID: "a2", Text: "tests pass"},
		{Kind: "turn_completed"},
		{Kind: "user_message", MessageID: "u2", Text: "second prompt"},
		{Kind: "turn_started"},
		{Kind: "text_delta", MessageID: "a3", Text: "five\n"},
		{Kind: "text_delta", MessageID: "a3", Text: "six\n"},
		{Kind: "text_delta", MessageID: "a3", Text: "seven"},
		{Kind: "tool_call", ToolCallID: "t2", Title: "Build", Status: "pending", Data: json.RawMessage(`{"command":"go build ./..."}`)},
		{Kind: "tool_output_delta", ToolCallID: "t2", Text: "building\n"},
		{Kind: "tool_update", ToolCallID: "t2", Status: "completed"},
		{Kind: "text_delta", MessageID: "a4", Text: "done"},
		{Kind: "turn_completed"},
	}
	events := make([]storage.ConversationEvent, len(kinds))
	for i, event := range kinds {
		event.SessionID = "native"
		events[i] = storage.ConversationEvent{ID: fmt.Sprintf("event-%d", i+1), ConversationID: "conversation", Sequence: int64(i + 1), Event: event}
	}
	return events
}

func TestPrependRejoinsItemsCutByPageBoundary(t *testing.T) {
	events := twoTurnTranscript()
	full := New()
	applyAll(t, full, events)
	want := full.Snapshot()
	tests := []struct {
		name string
		// first is the sequence the tail page starts at.
		first int64
	}{
		{name: "cut mid-message", first: 5},
		{name: "cut mid-tool-call", first: 9},
		{name: "cut at tool result", first: 10},
		{name: "cut mid-message in the last turn", first: 16},
		{name: "cut mid-tool-call in the last turn", first: 19},
		{name: "cut at a turn start", first: 13},
		{name: "whole transcript", first: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := New()
			// The tail page ends before the last two events, which arrive live.
			if err := m.Prepend(events[tt.first-1 : 20]); err != nil {
				t.Fatal(err)
			}
			applyAll(t, m, events[20:])
			if got := m.First(); got != tt.first {
				t.Errorf("First() after tail\n Recv: %#v\n Want %#v", got, tt.first)
			}
			if err := m.Prepend(events[:tt.first-1]); err != nil {
				t.Fatal(err)
			}
			if got := m.Snapshot(); !reflect.DeepEqual(got, want) {
				t.Errorf("Prepend(before %d)\n Recv: %#v\n Want %#v", tt.first, got, want)
			}
			if got := m.First(); got != 1 {
				t.Errorf("First() after older page\n Recv: %#v\n Want %#v", got, int64(1))
			}
		})
	}
}

func TestPrependRejectsGapAndKeepsLoadedTranscript(t *testing.T) {
	events := twoTurnTranscript()
	m := New()
	if err := m.Prepend(events[12:]); err != nil {
		t.Fatal(err)
	}
	want := m.Snapshot()
	if err := m.Prepend(events[:10]); !errors.Is(err, ErrSequenceGap) {
		t.Fatalf("gap error = %v", err)
	}
	if got := m.Snapshot(); !reflect.DeepEqual(got, want) || m.First() != 13 {
		t.Fatalf("rejected page changed the transcript\n Recv: %#v\n Want %#v", got, want)
	}
}

func TestPrependDoesNotReviveClearedPermissions(t *testing.T) {
	events := twoTurnTranscript()[:5]
	events = append(events, storage.ConversationEvent{ID: "event-6", ConversationID: "conversation", Sequence: 6, Event: conversation.Event{
		Kind: "permission", SessionID: "native", RequestID: "request", Options: []conversation.PermissionOption{{ID: "allow", Kind: "allow_once"}},
	}})
	m := New()
	if err := m.Prepend(events[3:]); err != nil {
		t.Fatal(err)
	}
	if got := len(m.Snapshot().Permissions); got != 1 {
		t.Fatalf("pending permissions = %d, want 1", got)
	}
	m.ClearPermissions()
	if err := m.Prepend(events[:3]); err != nil {
		t.Fatal(err)
	}
	if got := len(m.Snapshot().Permissions); got != 0 {
		t.Fatalf("older page revived %d cleared permissions", got)
	}
}

func TestLoadOlderOpensAtTailOnWholeTurns(t *testing.T) {
	events := twoTurnTranscript()
	full := New()
	applyAll(t, full, events)
	all := full.Snapshot().Items
	watermark := int64(len(events))
	tests := []struct {
		name     string
		pageSize int
		lines    int
		calls    int
		want     int64
	}{
		{name: "tail page cut mid-tool-call extends to the turn start", pageSize: 4, lines: 1, calls: 1, want: 13},
		{name: "tail page cut mid-message extends to the turn start", pageSize: 7, lines: 1, calls: 1, want: 13},
		{name: "tail page holding a turn start drops the partial turn before it", pageSize: 14, lines: 1, calls: 1, want: 13},
		{name: "one page holds the transcript", pageSize: 100, lines: 1, calls: 1, want: 1},
		{name: "more lines are loaded until the budget is met", pageSize: 4, lines: 8, calls: 1, want: 1},
		{name: "a met line budget loads nothing more", pageSize: 4, lines: 1, calls: 2, want: 13},
		{name: "empty line budget loads nothing more", pageSize: 4, lines: 0, calls: 1, want: 0},
		{name: "a turn longer than the bound starts mid-turn", pageSize: 1, lines: 1, calls: 1, want: 15},
		{name: "a later call completes the long turn", pageSize: 1, lines: 1000, calls: 3, want: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			page := func(_ context.Context, before int64) ([]storage.ConversationEvent, error) {
				return events[max(0, before-1-int64(tt.pageSize)) : before-1], nil
			}
			m := New()
			for range tt.calls {
				if err := m.LoadOlder(t.Context(), watermark, tt.lines, page); err != nil {
					t.Fatal(err)
				}
			}
			if got := m.First(); got != tt.want {
				t.Errorf("LoadOlder(page %d, lines %d) first sequence\n Recv: %#v\n Want %#v", tt.pageSize, tt.lines, got, tt.want)
			}
			got := m.Snapshot().Items
			if tt.want == 15 {
				// Mid-turn items are partial but present; only whole turns must match.
				return
			}
			if want := all[len(all)-len(got):]; !reflect.DeepEqual(got, want) {
				t.Errorf("LoadOlder(page %d, lines %d) items\n Recv: %#v\n Want %#v", tt.pageSize, tt.lines, got, want)
			}
		})
	}
}

func TestToolCallsClassifyAmuxAndKeepInput(t *testing.T) {
	tests := []struct {
		name      string
		event     conversation.Event
		wantAmux  bool
		wantInput string
	}{
		{name: "Claude amux MCP tool", event: conversation.Event{Title: "mcp__amux__task_get", Data: json.RawMessage(`{"content":[{"type":"tool_use","id":"call","input":{"task_id":"t1"}}]}`)}, wantAmux: true, wantInput: `{"task_id":"t1"}`},
		{name: "amux prefixed tool", event: conversation.Event{Title: "amux_memory_search"}, wantAmux: true},
		{name: "Codex amux MCP tool", event: conversation.Event{Title: "task_get", Data: json.RawMessage(`{"threadId":"thread","item":{"type":"mcpToolCall","server":"amux","tool":"task_get","arguments":{"task_id":"t1"}}}`)}, wantAmux: true, wantInput: `{"task_id":"t1"}`},
		{name: "Codex tool of another MCP server", event: conversation.Event{Title: "search", Data: json.RawMessage(`{"item":{"type":"mcpToolCall","server":"docs","tool":"search","arguments":{"query":"amux"}}}`)}, wantInput: `{"query":"amux"}`},
		{name: "Claude tool of another MCP server", event: conversation.Event{Title: "mcp__github__list_issues"}},
		{name: "Claude shell", event: conversation.Event{Title: "Bash", Data: json.RawMessage(`{"content":[{"type":"tool_use","id":"other","input":{"command":"ls"}},{"type":"tool_use","id":"call","input":{"command":"go test ./..."}}]}`)}, wantInput: `{"command":"go test ./..."}`},
		{name: "Codex shell", event: conversation.Event{Title: "go test ./...", Data: json.RawMessage(`{"item":{"type":"commandExecution","command":"go test ./..."}}`)}},
		{name: "ACP tool with raw input", event: conversation.Event{Title: "Edit file", Data: json.RawMessage(`{"sessionUpdate":"tool_call","rawInput":{"path":"a.go"},"content":[{"type":"content"}]}`)}, wantInput: `{"path":"a.go"}`},
		{name: "tool that mentions amux", event: conversation.Event{Title: "grep amux_"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.event.Kind, tt.event.SessionID, tt.event.ToolCallID = "tool_call", "session", "call"
			model := New()
			if err := model.Apply(storage.ConversationEvent{ID: "event", ConversationID: "conversation", Sequence: 1, Event: tt.event}); err != nil {
				t.Fatal(err)
			}
			item := model.Snapshot().Items[0]
			if item.Amux != tt.wantAmux || string(item.Input) != tt.wantInput {
				t.Errorf("tool call\n Recv: %#v, %#v\n Want %#v, %#v", item.Amux, string(item.Input), tt.wantAmux, tt.wantInput)
			}
		})
	}
}

func TestExpandAllCoversEveryLoadedToolCallAndSystemBlock(t *testing.T) {
	model := New()
	for i, event := range []conversation.Event{
		{Kind: "state", Status: "worker_starting", Text: "Agent starting: connect"},
		{Kind: "state", Status: "worker_connected", Text: "Agent process connected"},
		{Kind: "user_message", MessageID: "user", Text: "Run both"},
		{Kind: "tool_call", ToolCallID: "first", Title: "Bash"},
		{Kind: "tool_call", ToolCallID: "second", Title: "mcp__amux__task_get"},
	} {
		event.SessionID = "session"
		if err := model.Apply(storage.ConversationEvent{ID: fmt.Sprint("event-", i), ConversationID: "conversation", Sequence: int64(i + 1), Event: event}); err != nil {
			t.Fatal(err)
		}
	}
	steps := []struct {
		name                    string
		act                     func()
		wantTotal, wantExpanded int
	}{
		{name: "blocks start collapsed", act: func() {}, wantTotal: 3},
		{name: "one tool call expanded", act: func() { _ = model.SetExpanded("first", true) }, wantTotal: 3, wantExpanded: 1},
		{name: "system block expanded", act: func() { model.SetSystemExpanded("event-0", true) }, wantTotal: 3, wantExpanded: 2},
		{name: "expand all", act: func() { model.ExpandAll(true) }, wantTotal: 3, wantExpanded: 3},
		{name: "collapse all", act: func() { model.ExpandAll(false) }, wantTotal: 3},
		{name: "a reset forgets expanded blocks", act: func() { model.ExpandAll(true); model.ResetTranscript() }},
	}
	for _, step := range steps {
		step.act()
		total, expanded := model.Blocks()
		shown := 0
		tail, _ := model.Tail(WindowLines)
		for _, item := range tail.Items {
			if item.Expanded {
				shown++
			}
		}
		if total != step.wantTotal || expanded != step.wantExpanded || shown != step.wantExpanded {
			t.Fatalf("%s\n Recv: %#v blocks, %#v expanded, %#v shown expanded\n Want %#v blocks, %#v expanded", step.name, total, expanded, shown, step.wantTotal, step.wantExpanded)
		}
	}
}
