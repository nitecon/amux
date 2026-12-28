package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/google/uuid"
	"github.com/nitecon/amux/auth"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/conversation"
	"github.com/nitecon/amux/worker/identity/agent"
)

func TestConversationAPIReplaysTaskTranscriptAndFencesWorker(t *testing.T) {
	s, h := taskAPI(t)
	task, err := s.InsertTask(context.Background(), storage.TaskInsert{Project: "tasks", Title: "Chat task", Reporter: "user"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	actor := apiActor()
	created := taskRequest(h, "POST", "/v1/projects/tasks/tasks/"+task.ID+"/conversations", "", actor)
	if created.Code != 200 {
		t.Fatalf("create %d %s", created.Code, created.Body)
	}
	var c storage.Conversation
	if err = json.Unmarshal(created.Body.Bytes(), &c); err != nil || c.ID != task.ID || c.Generation != 1 {
		t.Fatal(err)
	}
	path := "/v1/projects/tasks/conversations/" + c.ID
	bound := taskRequest(h, "PUT", path+"/session", `{"native_session_id":"provider-session","generation":1}`, actor)
	if bound.Code != 200 {
		t.Fatalf("bind %d %s", bound.Code, bound.Body)
	}
	input := conversation.Append{ID: uuid.NewString(), Generation: 1, Event: conversation.Event{Kind: "tool_call", SessionID: "provider-session", ToolCallID: "tool-1", Title: "Inspect", Status: "pending"}}
	server := httptest.NewServer(h)
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	connect := func(owner *agent.Origin) (*websocket.Conn, *http.Response, error) {
		header := http.Header{"Authorization": []string{"Bearer task-key"}}
		header.Set("X-Agent-Session-Id", owner.SessionID)
		header.Set("X-Agent-Instance-Id", owner.InstanceID)
		header.Set("X-Agent-Provider", owner.Provider)
		header.Set("X-Agent-OS", owner.OS)
		return websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+path+"/append", &websocket.DialOptions{HTTPHeader: header})
	}
	first, _, err := connect(actor)
	if err != nil {
		t.Fatal(err)
	}
	if err := wsjson.Write(ctx, first, input); err != nil {
		t.Fatal(err)
	}
	// A committed frame is present before the client reads its receipt.
	for {
		thread, err := s.Conversation(ctx, "tasks", task.ID)
		if err != nil {
			t.Fatal(err)
		}
		if thread.Watermark == 1 {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("event was not committed")
		case <-time.After(time.Millisecond):
		}
	}
	first.CloseNow()
	connection, _, err := connect(actor)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.CloseNow()
	var receipt conversation.AppendReceipt
	if err := wsjson.Write(ctx, connection, input); err != nil {
		t.Fatal(err)
	}
	if err := wsjson.Read(ctx, connection, &receipt); err != nil || receipt.Status != 200 || receipt.Sequence != 1 || receipt.ID != input.ID {
		t.Fatalf("reconnect receipt %+v %v", receipt, err)
	}
	replay := taskRequest(h, "GET", path+"/events?after=0&limit=10", "", nil)
	var events []storage.ConversationEvent
	if replay.Code != 200 || json.Unmarshal(replay.Body.Bytes(), &events) != nil || len(events) != 1 || events[0].Event.ToolCallID != "tool-1" {
		t.Fatalf("replay %d %s", replay.Code, replay.Body)
	}
	other := *actor
	other.InstanceID = uuid.NewString()
	resume := taskRequest(h, "POST", path+"/resume", `{"previous_instance_id":"`+actor.InstanceID+`","generation":1}`, &other)
	if resume.Code != 200 {
		t.Fatalf("resume %d %s", resume.Code, resume.Body)
	}
	if err := wsjson.Write(ctx, connection, input); err != nil {
		t.Fatal(err)
	}
	if err := wsjson.Read(ctx, connection, &receipt); err != nil || receipt.Status != 409 {
		t.Fatalf("open stale writer accepted: %+v %v", receipt, err)
	}
	if _, stale, err := connect(actor); err == nil || stale == nil || stale.StatusCode != 409 {
		t.Fatalf("stale retry accepted: %v %v", stale, err)
	}
	foreign := taskRequest(h, "GET", "/v1/projects/foreign/conversations/"+c.ID, "", nil)
	if foreign.Code != 404 {
		t.Fatalf("cross-project read %d %s", foreign.Code, foreign.Body)
	}
}

func TestConversationAPIRejectsMalformedRequests(t *testing.T) {
	s, h := taskAPI(t)
	task, err := s.InsertTask(context.Background(), storage.TaskInsert{Project: "tasks", Title: "Chat task", Reporter: "user"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	actor := apiActor()
	c, err := s.CreateConversation(context.Background(), "tasks", task.ID, actor)
	if err != nil {
		t.Fatal(err)
	}
	path := "/v1/projects/tasks/conversations/" + c.ID
	if res := taskRequest(h, http.MethodPost, "/v1/projects/tasks/conversations", "", nil); res.Code != http.StatusBadRequest {
		t.Fatalf("taskless create without origin: %d %s", res.Code, res.Body)
	}
	for _, test := range []struct {
		method, suffix, body string
		actor                *agent.Origin
		code                 int
	}{
		{"PUT", "/session", `{"native_session_id":"native"}`, nil, 400},
		{"PUT", "/session", `null`, actor, 400},
		{"PUT", "/session", `{"native_session_id":""}`, actor, 400},
		{"PUT", "/session", `{"native_session_id":"native","unknown":true}`, actor, 400},
		{"POST", "/resume", `{}`, actor, 400},
		{"POST", "/events", `{"id":"bad","event":{}}`, actor, 405},
		{"GET", "/events?after=-1", "", nil, 400},
		{"GET", "/events?limit=1001", "", nil, 400},
		{"GET", "/events?after=0&after=1", "", nil, 400},
		{"GET", "/events?unknown=1", "", nil, 400},
	} {
		res := taskRequest(h, test.method, path+test.suffix, test.body, test.actor)
		if res.Code != test.code {
			t.Fatalf("%s %s: %d %s", test.method, test.suffix, res.Code, res.Body)
		}
	}
}

func TestConversationStreamReplaysReconnectsAndDrains(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s, h := taskAPI(t)
	task, err := s.InsertTask(ctx, storage.TaskInsert{Project: "tasks", Title: "Streaming chat", Reporter: "user"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	actor := apiActor()
	c, err := s.CreateConversation(ctx, "tasks", task.ID, actor)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.BindConversationSession(ctx, "tasks", c.ID, "native", actor); err != nil {
		t.Fatal(err)
	}
	appendText := func(text string) {
		t.Helper()
		if _, err := s.AppendConversationEvent(ctx, "tasks", c.ID, uuid.NewString(), conversation.Event{Kind: "text_delta", SessionID: "native", Text: text}, actor); err != nil {
			t.Fatal(err)
		}
	}
	appendText("before connect")
	srv := httptest.NewServer(h)
	defer srv.Close()
	shutdown := h.(interface{ ShutdownStreams(context.Context) error })
	defer shutdown.ShutdownStreams(ctx)
	url := "ws" + strings.TrimPrefix(srv.URL, "http") + "/v1/projects/tasks/conversations/" + c.ID + "/stream"
	dial := func(after string) *websocket.Conn {
		t.Helper()
		conn, _, err := websocket.Dial(ctx, url+"?after="+after, &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": []string{"Bearer task-key"}}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.CloseNow() })
		ready := readStream(t, conn)
		if string(ready["type"]) != `"ready"` || string(ready["version"]) != "1" {
			t.Fatalf("ready %v", ready)
		}
		return conn
	}
	readEvent := func(conn *websocket.Conn, sequence int64, text string) {
		t.Helper()
		frame := readStream(t, conn)
		var event storage.ConversationEvent
		if string(frame["type"]) != `"event"` || json.Unmarshal(frame["event"], &event) != nil || event.Sequence != sequence || event.Event.Text != text {
			t.Fatalf("event %v", frame)
		}
	}
	first := dial("0")
	readEvent(first, 1, "before connect")
	appendText("live")
	readEvent(first, 2, "live")
	first.CloseNow()
	appendText("during disconnect")
	resumed := dial("2")
	readEvent(resumed, 3, "during disconnect")
	if err := shutdown.ShutdownStreams(ctx); err != nil {
		t.Fatal(err)
	}
	if _, _, err := resumed.Read(ctx); err == nil {
		t.Fatal("conversation stream survived server shutdown")
	}
}

func TestConversationStreamFencesResetButPreservesReconnectGeneration(t *testing.T) {
	store, handler := taskAPI(t)
	actor := apiActor()
	owner := auth.WithEnrolledMachine(auth.WithPrincipal(t.Context(), "test-agent-host"), "test-agent-host")
	slot := 1
	identity, err := store.RegisterTarget(owner, "tasks", storage.TargetRegistration{
		Origin: *actor, Generation: actor.InstanceID, Slot: &slot,
	}, time.Now())
	if err != nil || identity.Agent == nil {
		t.Fatalf("register agent: %+v %v", identity, err)
	}
	thread, err := store.CreateConversationWithPrincipal(owner, "tasks", "", actor, nil, "test-agent-host")
	if err != nil || thread.ID != identity.Agent.ID {
		t.Fatalf("open agent thread: %+v %v", thread, err)
	}
	if _, err := store.BindThreadSession(owner, "tasks", thread.ID, "native", 1, actor, "test-agent-host"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendThreadEvent(owner, "tasks", thread.ID, 1, uuid.NewString(), conversation.Event{
		Kind: "text_delta", SessionID: "native", Text: "committed before reconnect",
	}, actor); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	streamURL := "ws" + strings.TrimPrefix(server.URL, "http") + "/v1/projects/tasks/conversations/" + thread.ID + "/stream"
	dial := func(query string) (*websocket.Conn, *http.Response, error) {
		return websocket.Dial(ctx, streamURL+query, &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": []string{"Bearer task-key"}}})
	}
	old, _, err := dial("?generation=1&after=1")
	if err != nil {
		t.Fatal(err)
	}
	defer old.CloseNow()
	ready := readStream(t, old)
	if string(ready["type"]) != `"ready"` || string(ready["generation"]) != "1" {
		t.Fatalf("reconnect changed generation: %v", ready)
	}
	reset, err := store.ResetStandaloneThread(owner, "tasks", thread.ID, 1, actor)
	if err != nil || reset.Watermark != 0 || reset.Generation != 2 {
		t.Fatalf("reset: %+v %v", reset, err)
	}
	frame := readStream(t, old)
	if string(frame["type"]) != `"reset"` || string(frame["generation"]) != "2" {
		t.Fatalf("old stream saw no reset: %v", frame)
	}
	if _, response, err := dial("?generation=1&after=1"); err == nil || response == nil || response.StatusCode != 409 {
		t.Fatalf("old cursor was accepted: %v %v", response, err)
	}
	fresh, _, err := dial("?generation=2&after=0")
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.CloseNow()
	ready = readStream(t, fresh)
	if string(ready["generation"]) != "2" {
		t.Fatalf("new session was not ready: %v", ready)
	}
}

func TestRestartMissingThreadRequiresOwningPrincipalAndExecution(t *testing.T) {
	s, _ := taskAPI(t)
	actor := apiActor()
	ctx := auth.WithPrincipal(t.Context(), "owner")
	task, err := s.InsertTask(ctx, storage.TaskInsert{Project: "tasks", Title: "recovery", Reporter: "user"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	thread, err := s.CreateConversationWithPrincipal(ctx, "tasks", task.ID, actor, nil, "owner")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.BindThreadSession(ctx, "tasks", thread.ID, "old", thread.Generation, actor, "owner"); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	newAPI(s, "task-key").registerConversationRoutes(mux)
	request := func(principal, instance string) *httptest.ResponseRecorder {
		body := fmt.Sprintf(`{"native_session_id":"old","generation":%d}`, thread.Generation)
		r := httptest.NewRequest(http.MethodPost, "/v1/projects/tasks/conversations/"+thread.ID+"/restart-missing-session", strings.NewReader(body))
		r.Header.Set("X-Agent-Session-Id", actor.SessionID)
		r.Header.Set("X-Agent-Instance-Id", instance)
		r.Header.Set("X-Agent-Provider", actor.Provider)
		r.Header.Set("X-Agent-OS", actor.OS)
		r = r.WithContext(auth.WithPrincipal(r.Context(), principal))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	for _, tc := range []struct{ principal, instance string }{{"other", actor.InstanceID}, {"owner", uuid.NewString()}} {
		if w := request(tc.principal, tc.instance); w.Code != http.StatusConflict {
			t.Fatalf("unowned restart accepted: %d %s", w.Code, w.Body)
		}
	}
	if w := request("owner", actor.InstanceID); w.Code != http.StatusOK {
		t.Fatalf("owner restart: %d %s", w.Code, w.Body)
	}
}

func TestConversationEventsRoutePagesBackward(t *testing.T) {
	ctx := context.Background()
	s, h := taskAPI(t)
	task, err := s.InsertTask(ctx, storage.TaskInsert{Project: "tasks", Title: "Chat task", Reporter: "user"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	actor := apiActor()
	c, err := s.CreateConversation(ctx, "tasks", task.ID, actor)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.BindConversationSession(ctx, "tasks", c.ID, "native", actor); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 5; i++ {
		if _, err = s.AppendConversationEvent(ctx, "tasks", c.ID, uuid.NewString(), conversation.Event{Kind: "text_delta", SessionID: "native", Text: "delta"}, actor); err != nil {
			t.Fatal(err)
		}
	}
	path := "/v1/projects/tasks/conversations/" + c.ID
	tests := []struct {
		name  string
		query string
		code  int
		want  []int64
	}{
		{name: "tail page", query: "/events?before=6&limit=2", code: 200, want: []int64{4, 5}},
		{name: "older page with generation", query: "/events?before=4&limit=2&generation=1", code: 200, want: []int64{2, 3}},
		{name: "start of transcript", query: "/events?before=1", code: 200, want: []int64{}},
		{name: "no cursor keeps forward paging", query: "/events?limit=2", code: 200, want: []int64{1, 2}},
		{name: "forward paging unchanged", query: "/events?after=3", code: 200, want: []int64{4, 5}},
		{name: "zero before", query: "/events?before=0", code: 400},
		{name: "both cursors", query: "/events?after=0&before=3", code: 400},
		{name: "limit over cap", query: "/events?before=6&limit=1001", code: 400},
		{name: "beyond the watermark", query: "/events?before=7", code: 409},
		{name: "superseded generation", query: "/events?before=6&generation=2", code: 409},
		{name: "commands do not page backward", query: "/commands?before=2", code: 400},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := taskRequest(h, http.MethodGet, path+tt.query, "", nil)
			if res.Code != tt.code {
				t.Fatalf("GET %s status\n Recv: %#v\n Want %#v", tt.query, res.Code, tt.code)
			}
			if tt.code != 200 {
				return
			}
			var events []storage.ConversationEvent
			if err := json.Unmarshal(res.Body.Bytes(), &events); err != nil {
				t.Fatal(err)
			}
			got := []int64{}
			for _, event := range events {
				got = append(got, event.Sequence)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("GET %s\n Recv: %#v\n Want %#v", tt.query, got, tt.want)
			}
		})
	}
}
