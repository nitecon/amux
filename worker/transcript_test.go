package worker

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/nitecon/amux/conversation"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/identity/agent"
	"github.com/nitecon/amux/storage"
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
