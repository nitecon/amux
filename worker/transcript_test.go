package worker

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/conversation"
	"github.com/nitecon/amux/worker/identity/agent"
)

func TestFreshWorkerPreloadsEveryEntryAndAttributedTaskComment(t *testing.T) {
	id := uuid.NewString()
	owner := agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "claude", OS: "windows"}
	author := agent.Attribution{AgentID: uuid.NewString(), DisplayName: "Previous contributor",
		Origin: agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "codex", OS: "linux"}}
	const instructions = "Verify the published branch with the Windows toolchain"
	longToolResult := strings.Repeat("complete early report ", 1000) + "last line of detailed tool output"
	const watermark = 651
	thread := storage.Conversation{ID: id, ProjectIdent: "tasks", TaskID: id, Owner: owner, Generation: 1, Watermark: watermark}
	handler := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		encode := json.NewEncoder(w)
		switch req.URL.Path {
		case "/v1/projects/tasks/conversations/" + id:
			_ = encode.Encode(thread)
		case "/v1/projects/tasks/conversations/" + id + "/events":
			after, _ := strconv.ParseInt(req.URL.Query().Get("after"), 10, 64)
			events := make([]storage.ConversationEvent, 0, 100)
			for seq := after + 1; seq <= min(watermark+1, after+100); seq++ {
				event := conversation.Event{Kind: "text_delta", SessionID: "previous", Text: "ordinary output"}
				if seq == 1 {
					event = conversation.Event{Kind: "tool_output_delta", SessionID: "previous", ToolCallID: "first-tool", Text: longToolResult}
				}
				if seq == 2 {
					event = conversation.Event{Kind: "user_message", SessionID: "previous", Text: "original user input", Data: json.RawMessage(`{"amux_prompt_context":{"knowledge":["internal-receipt"]},"keep":"metadata"}`)}
				}
				if seq > watermark {
					event.Text = "after captured watermark"
				}
				events = append(events, storage.ConversationEvent{ID: uuid.NewString(), ConversationID: id, Sequence: seq, Author: &author, Event: event})
			}
			_ = encode.Encode(events)
		case "/v1/projects/tasks/tasks/" + id:
			_ = encode.Encode(struct {
				storage.Task
				Comments []storage.TaskComment `json:"comments"`
				Count    int                   `json:"comment_count"`
			}{storage.Task{ID: id, ProjectIdent: "tasks", Status: "in_progress", Handoff: &storage.TaskHandoffReceipt{Instructions: instructions, Previous: author.Origin}}, []storage.TaskComment{{ID: uuid.NewString(), TaskID: id,
				Content: "Handoff: use the first tool result", Attribution: &author}}, 1})
		default:
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(handler.Close)
	client, err := gatewayclient.New(handler.URL, "fixture", handler.Client())
	if err != nil {
		t.Fatal(err)
	}
	text, at, err := preloadConversation(t.Context(), client, &storage.WorkerRun{
		Project: "tasks", ConversationID: id, Owner: owner, ThreadGeneration: 1,
	}, nil)
	if err != nil || at != watermark {
		t.Fatalf("transcript watermark %d %v", at, err)
	}
	if !strings.Contains(text, instructions) {
		t.Fatal("first provider prompt lacks the recorded handoff instructions")
	}
	if strings.Count(text, `"sequence":`) != watermark || !strings.Contains(text, longToolResult) || !strings.Contains(text, author.DisplayName) ||
		!strings.Contains(text, author.AgentID) || !strings.Contains(text, "Handoff: use the first tool result") || strings.Contains(text, "after captured watermark") {
		t.Fatal("preload dropped or included entries outside the captured server history")
	}
	if strings.Contains(text, "amux_prompt_context") || strings.Contains(text, "internal-receipt") || !strings.Contains(text, `"keep":"metadata"`) || !strings.Contains(text, "original user input") {
		t.Fatal("fresh provider history leaked internal receipts or lost original data")
	}
}

func TestProviderReplayOmitsHandoffNoiseButPreservesGatewayTranscript(t *testing.T) {
	for _, native := range []string{"", "replacement-native"} {
		name := "fresh"
		if native != "" {
			name = "resumed recovery"
		}
		t.Run(name, func(t *testing.T) {
			id := uuid.NewString()
			owner := agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "codex", OS: "windows"}
			events := make([]storage.ConversationEvent, 0, 7005)
			appendEvent := func(event conversation.Event) {
				events = append(events, storage.ConversationEvent{ID: uuid.NewString(), ConversationID: id, Sequence: int64(len(events) + 1), Event: event})
			}
			const authored = "Do not lose this original user instruction"
			const toolID = "original-tool"
			toolText := strings.Repeat("complete tool output ", 3000)
			appendEvent(conversation.Event{Kind: "user_message", SessionID: "old", Text: authored, Data: json.RawMessage(`{"amux_prompt_context":{"knowledge":["private-receipt"]},"keep":"original"}`)})
			appendEvent(conversation.Event{Kind: "tool_output_delta", SessionID: "old", ToolCallID: toolID, Text: toolText})
			appendEvent(conversation.Event{Kind: "content", SessionID: "old", Text: "original provider content"})
			noise := strings.Repeat("operational-handoff-metadata-", 26)
			for i := 0; i < 7000; i++ {
				appendEvent(conversation.Event{Kind: "owner_handoff", SessionID: "old", Text: noise})
			}
			appendEvent(conversation.MissingThreadRecoveryEvent("old", owner.SessionID, 1))
			raw, err := json.Marshal(events)
			if err != nil {
				t.Fatal(err)
			}
			if len(raw) <= 4<<20 {
				t.Fatalf("fixture is too small: %d", len(raw))
			}
			thread := storage.Conversation{ID: id, ProjectIdent: "tasks", TaskID: id, Owner: owner, Generation: 1, Watermark: int64(len(events)), NativeSessionID: native}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				enc := json.NewEncoder(w)
				switch r.URL.Path {
				case "/v1/projects/tasks/conversations/" + id:
					_ = enc.Encode(thread)
				case "/v1/projects/tasks/conversations/" + id + "/events":
					after, _ := strconv.Atoi(r.URL.Query().Get("after"))
					end := min(len(events), after+100)
					if after > len(events) {
						after = len(events)
					}
					_ = enc.Encode(events[after:end])
				case "/v1/projects/tasks/tasks/" + id:
					_ = enc.Encode(struct {
						storage.Task
						Comments []storage.TaskComment `json:"comments"`
						Count    int                   `json:"comment_count"`
					}{Task: storage.Task{ID: id, ProjectIdent: "tasks", Status: "in_progress"}})
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			client, err := gatewayclient.New(server.URL, "fixture", server.Client())
			if err != nil {
				t.Fatal(err)
			}
			run := storage.WorkerRun{Project: "tasks", ConversationID: id, Owner: owner, ThreadGeneration: 1, NativeSessionID: native}
			text, watermark, err := preloadConversation(t.Context(), client, &run, nil)
			if err != nil || watermark != thread.Watermark {
				t.Fatalf("preload watermark=%d err=%v", watermark, err)
			}
			if len(text) >= 4<<20 {
				t.Fatalf("provider context exceeds RPC frame: %d", len(text))
			}
			frame, err := json.Marshal(map[string]any{"id": 1, "method": "turn/start", "params": map[string]any{"threadId": native, "input": []map[string]any{{"type": "text", "text": text, "text_elements": []any{}}}}})
			if err != nil || len(frame)+1 >= 4<<20 {
				t.Fatalf("serialized provider frame too large: %d, %v", len(frame)+1, err)
			}
			if strings.Contains(text, "owner_handoff") || strings.Contains(text, noise) || strings.Contains(text, "private-receipt") {
				t.Fatal("operational event or receipt leaked into context")
			}
			for _, want := range []string{authored, toolID, toolText, "original provider content", `"keep":"original"`} {
				if !strings.Contains(text, want) {
					t.Fatalf("authored or tool context lost: %.80s", want)
				}
			}
			replay := make([]storage.ConversationEvent, 0, len(events))
			if err = client.ReplayConversation(t.Context(), thread, 0, func(event storage.ConversationEvent) error { replay = append(replay, event); return nil }); err != nil {
				t.Fatal(err)
			}
			after, err := json.Marshal(replay)
			if err != nil {
				t.Fatal(err)
			}
			if string(after) != string(raw) {
				t.Fatal("gateway transcript changed")
			}
		})
	}
}

func TestRestoredHistoryFitsProviderFrame(t *testing.T) {
	id := uuid.NewString()
	owner := agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "codex", OS: "linux"}
	thread := storage.Conversation{ID: id, ProjectIdent: "tasks", Owner: owner, Generation: 1, Watermark: 3}
	entries := []storage.ConversationEvent{
		{ConversationID: id, Sequence: 1, Event: conversation.Event{Kind: "text_delta", Text: strings.Repeat("old \"\\\n", 300000)}},
		{ConversationID: id, Sequence: 2, Event: conversation.Event{Kind: "text_delta", Text: strings.Repeat("recent \"\\\n", 100000)}},
		{ConversationID: id, Sequence: 3, Event: conversation.Event{Kind: "user_message", Text: "newest instruction"}},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/events") {
			after, _ := strconv.Atoi(r.URL.Query().Get("after"))
			_ = json.NewEncoder(w).Encode(entries[after:min(after+1, len(entries))])
			return
		}
		_ = json.NewEncoder(w).Encode(thread)
	}))
	defer server.Close()
	client, err := gatewayclient.New(server.URL, "fixture", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	text, at, err := preloadConversation(t.Context(), client, &storage.WorkerRun{Project: "tasks", ConversationID: id, Owner: owner, ThreadGeneration: 1}, nil)
	if err != nil || at != 3 {
		t.Fatalf("preload %d %v", at, err)
	}
	frame, _ := json.Marshal(map[string]any{"text": text})
	if len(frame) >= 1<<20 {
		t.Fatalf("restored frame is unbounded: %d bytes", len(frame))
	}
	if strings.Contains(text, "old ") || !strings.Contains(text, "newest instruction") {
		t.Fatal("did not retain newest history")
	}
}

func TestRestoredContextAllowsCurrentRequestAndEscaping(t *testing.T) {
	prior := strings.Repeat("old history\n", 400000) + "newest history\nCurrent request:\n"
	request := strings.Repeat("\"\\\n", 100000)
	bounded := boundRestoredContext(prior, request)
	frame, _ := json.Marshal(map[string]any{"text": bounded + request})
	if len(frame) >= 1<<20 {
		t.Fatalf("frame too large: %d", len(frame))
	}
	if !strings.HasSuffix(bounded, "newest history\nCurrent request:\n") {
		t.Fatal("recent history lost")
	}
	if !strings.Contains(bounded, "omitted") {
		t.Fatal("missing truncation notice")
	}
	if got := boundRestoredContext(prior, strings.Repeat("x", 4<<20)); got != "" {
		t.Fatal("history competes with oversized current request")
	}
}

func TestProviderContextLimitRecognizesFrameLimit(t *testing.T) {
	for _, text := range []string{"provider RPC error -32602: Input exceeds the maximum length of 1048576 characters.", "outbound provider RPC frame exceeds limit", "provider RPC frame exceeds limit or contains invalid UTF-8", "read Claude stream frame (maximum 4194304 bytes): bufio.Scanner: token too long"} {
		if !providerContextLimit(fmt.Errorf("wrapped: %s", text)) {
			t.Fatalf("unrecognized frame limit: %s", text)
		}
	}
	if providerContextLimit(nil) || providerContextLimit(fmt.Errorf("authentication failed")) {
		t.Fatal("unrelated failure classified as context limit")
	}
}

func TestProviderConcurrencyLimit(t *testing.T) {
	tests := []struct {
		name string
		text string
		want bool
	}{
		{name: "too many concurrent sessions", text: "Too many concurrent sessions for this account", want: true},
		{name: "too many concurrent requests", text: "API Error: too many concurrent requests", want: true},
		{name: "concurrent sessions limit", text: "You have reached the limit of concurrent sessions", want: true},
		{name: "concurrent agents limit", text: "account exceeded its concurrent agents", want: true},
		{name: "concurrency limit", text: "Concurrency limit reached, try again later", want: true},
		{name: "maximum number of concurrent", text: "Maximum number of concurrent connections exceeded", want: true},
		{name: "wrapped provider error", text: "provider start: rpc error: TOO MANY CONCURRENT SESSIONS", want: true},
		{name: "rate limit", text: "429 Too Many Requests: rate limit exceeded", want: false},
		{name: "usage limit", text: "You have hit your usage limit. Upgrade your plan.", want: false},
		{name: "context limit", text: "prompt is too long: context length exceeded", want: false},
		{name: "ordinary failure", text: "fixture provider failed", want: false},
		{name: "empty", text: "", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := providerConcurrencyLimit(tt.text); got != tt.want {
				t.Errorf("providerConcurrencyLimit(%q)\n Recv: %#v\n Want %#v", tt.text, got, tt.want)
			}
		})
	}
}
