package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/identity/agent"
)

func TestGetProjectMessageThreadValidatesRouteAndTupleResponse(t *testing.T) {
	var requests atomic.Int32
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != "/v1/projects/demo/messages/42/thread" {
			t.Errorf("request=%s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer thread-key" || r.Header.Get("X-Agent-Session-Id") != "" {
			t.Errorf("thread read headers=%v", r.Header)
		}
		_, _ = fmt.Fprint(w, `{"root":{"id":40,"project_ident":"demo","source":"user","content":"question","sent_at":10,"message_type":"message"},"state":"answered","replies":[{"id":42,"project_ident":"demo","source":"agent","content":"answer","sent_at":11,"parent_message_id":40,"message_type":"reply"}],"confirmations":[["session-a",12],["session-b",13]]}`)
	}))
	defer host.Close()
	client, err := New(host.URL, "thread-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	thread, err := client.GetProjectMessageThread(context.Background(), "DEMO", 42)
	if err != nil || thread.Root.ID != 40 || thread.State != "answered" || len(thread.Replies) != 1 || len(thread.Confirmations) != 2 {
		t.Fatalf("thread=%+v err=%v", thread, err)
	}
	if thread.Confirmations[0].AgentID != "session-a" || thread.Confirmations[0].ConfirmedAt != 12 || requests.Load() != 1 {
		t.Fatalf("confirmation decode=%+v requests=%d", thread.Confirmations, requests.Load())
	}
}

func TestGetProjectMessageThreadRejectsMalformedOrMismatchedResponses(t *testing.T) {
	actorProject := "demo"
	for _, body := range []string{
		`{"root":{"id":40,"project_ident":"other"},"state":"open","replies":[],"confirmations":[]}`,
		`{"root":{"id":40,"project_ident":"demo"},"state":"unknown","replies":[],"confirmations":[]}`,
		`{"root":{"id":40,"project_ident":"demo"},"state":"open","replies":null,"confirmations":[]}`,
		`{"root":{"id":40,"project_ident":"demo"},"state":"open","replies":[],"confirmations":[["agent"]]}`,
		`{"root":{"id":40,"project_ident":"demo"},"state":"open","replies":[{"id":42,"project_ident":"other","parent_message_id":40}],"confirmations":[]}`,
		`{"root":{"id":40,"project_ident":"demo"},"state":"open","replies":[],"confirmations":[]}`,
	} {
		t.Run(body, func(t *testing.T) {
			host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = fmt.Fprint(w, body) }))
			defer host.Close()
			client, err := New(host.URL, "thread-key", nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := client.GetProjectMessageThread(context.Background(), actorProject, 42); err == nil {
				t.Fatalf("accepted invalid thread response %s", body)
			}
		})
	}
}

func TestGetProjectMessageThreadRejectsInvalidRequestWithoutHTTP(t *testing.T) {
	var requests atomic.Int32
	host := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests.Add(1) }))
	defer host.Close()
	client, err := New(host.URL, "thread-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		project string
		id      int64
	}{
		{project: " ", id: 1},
		{project: "demo", id: 0},
		{project: "demo", id: -1},
	} {
		if _, err := client.GetProjectMessageThread(context.Background(), tc.project, tc.id); err == nil {
			t.Errorf("accepted project=%q ID=%d", tc.project, tc.id)
		}
	}
	if requests.Load() != 0 {
		t.Fatalf("invalid arguments sent %d HTTP requests", requests.Load())
	}
}

func TestInlineProjectMessageReadsAndUncertainWritesMatchSourceContract(t *testing.T) {
	actor := projectMessageActor()
	body := "handoff\nUnicode: λ; literal quotes: \"text\"; shell: $(never executed)"
	subject := "Review"
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		number := requests.Add(1)
		switch number {
		case 1:
			if r.Method != http.MethodGet || r.URL.Path != "/v1/projects/demo/messages" {
				t.Errorf("list request = %s %s", r.Method, r.URL.String())
			}
			if r.URL.Query().Get("state") != "all" || r.URL.Query().Get("limit") != "2" || r.URL.Query().Get("offset") != "5" {
				t.Errorf("list query = %s", r.URL.RawQuery)
			}
			assertNoProjectMessageOriginHeaders(t, r)
			_, _ = fmt.Fprint(w, `{"threads":[],"counts":{"human_open":0,"agent_open":0,"alerts_open":0,"system_open":0,"resolved":0}}`)
		case 2:
			if r.Method != http.MethodGet || r.URL.Path != "/v1/projects/demo/messages/42/thread" {
				t.Errorf("thread request = %s %s", r.Method, r.URL.String())
			}
			assertNoProjectMessageOriginHeaders(t, r)
			_, _ = fmt.Fprint(w, `{"root":{"id":42,"project_ident":"demo","source":"agent","external_message_id":"external-42","content":"handoff","sent_at":1,"confirmed_at":null,"parent_message_id":null,"agent_id":"`+actor.SessionID+`","message_type":"message","subject":"Review","hostname":"host","event_at":1,"deliver_to_agents":false,"author_kind":"agent","resolved_at":null,"resolved_by":null},"state":"open","replies":[],"confirmations":[]}`)
		case 3:
			if r.Method != http.MethodPost || r.URL.Path != "/v1/projects/demo/messages" {
				t.Errorf("send request = %s %s", r.Method, r.URL.String())
			}
			assertProjectMessageOriginHeaders(t, r, actor)
			var sent ProjectMessageInput
			if err := json.NewDecoder(r.Body).Decode(&sent); err != nil {
				t.Errorf("decode sent message: %v", err)
			} else if sent.Body == nil || *sent.Body != body || sent.Subject == nil || *sent.Subject != subject {
				t.Errorf("sent text changed: %#v", sent)
			}
			_, _ = fmt.Fprint(w, `{"message_id":42,"external_message_id":"external-42"}`)
		case 4:
			assertProjectMessageOriginHeaders(t, r, actor)
			_, _ = fmt.Fprint(w, `{"external_message_id":"missing-canonical-id"}`)
		case 5:
			assertProjectMessageOriginHeaders(t, r, actor)
			http.Error(w, `{"error":"notifier unavailable"}`, http.StatusServiceUnavailable)
		default:
			t.Errorf("unexpected request %d: %s %s", number, r.Method, r.URL.String())
			http.Error(w, "unexpected", http.StatusInternalServerError)
		}
	}))
	defer server.Close()
	client, err := New(server.URL, "test-only", nil)
	if err != nil {
		t.Fatal(err)
	}

	limit := uint64(2)
	list, err := client.ListProjectMessageThreads(context.Background(), "demo", ProjectMessageListQuery{State: "all", Limit: &limit, Offset: 5})
	if err != nil || list == nil || list.Threads == nil {
		t.Fatalf("message list=%+v err=%v", list, err)
	}
	thread, err := client.GetProjectMessageThread(context.Background(), "demo", 42)
	if err != nil || thread == nil || thread.Root.ID != 42 {
		t.Fatalf("message thread=%+v err=%v", thread, err)
	}
	receipt, err := client.SendProjectMessage(context.Background(), "demo", ProjectMessageInput{Body: &body, Subject: &subject}, actor)
	if err != nil || receipt == nil || receipt.MessageID != 42 || receipt.ExternalMessageID != "external-42" {
		t.Fatalf("message receipt=%+v err=%v", receipt, err)
	}
	next := "next"
	if _, err := client.SendProjectMessage(context.Background(), "demo", ProjectMessageInput{Body: &next}, actor); err == nil || !strings.Contains(err.Error(), "outcome is not confirmed") {
		t.Fatalf("missing canonical ID error=%v", err)
	}
	if _, err := client.SendProjectMessage(context.Background(), "demo", ProjectMessageInput{Body: &next}, actor); err == nil || !strings.Contains(err.Error(), "outcome is not confirmed") {
		t.Fatalf("503 error=%v", err)
	} else {
		var httpErr *HTTPError
		if !errors.As(err, &httpErr) || httpErr.Status != http.StatusServiceUnavailable {
			t.Fatalf("503 status was not preserved: %v", err)
		}
	}
	if _, err := client.GetProjectMessageThread(context.Background(), "demo", 0); err == nil {
		t.Fatal("zero thread ID was not rejected locally")
	}
	blank := "  "
	if _, err := client.SendProjectMessage(context.Background(), "demo", ProjectMessageInput{Body: &blank}, actor); err == nil {
		t.Fatal("blank message was not rejected locally")
	}
	if requests.Load() != 5 {
		t.Fatalf("requests=%d, want exactly five without retries or validation traffic", requests.Load())
	}
}

func TestProjectMessageEncodedLimitAppliesToRootReplyAndAction(t *testing.T) {
	const maxBytes = 1 << 20
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read message body: %v", err)
		}
		if len(raw) != maxBytes {
			t.Errorf("encoded request size=%d, want %d", len(raw), maxBytes)
		}
		_, _ = fmt.Fprint(w, `{"message_id":1,"external_message_id":"internal:1"}`)
	}))
	defer server.Close()
	client, err := New(server.URL, "test-only", nil)
	if err != nil {
		t.Fatal(err)
	}
	actor := projectMessageActor()
	subject := "Review"
	emptyBody := ""
	template, err := json.Marshal(ProjectMessageInput{Body: &emptyBody, Subject: &subject})
	if err != nil {
		t.Fatal(err)
	}
	body := strings.Repeat("x", maxBytes-len(template))
	input := ProjectMessageInput{Body: &body, Subject: &subject}
	encoded, err := json.Marshal(input)
	if err != nil || len(encoded) != maxBytes {
		t.Fatalf("boundary input size=%d err=%v, want exactly %d", len(encoded), err, maxBytes)
	}
	if _, err := client.SendProjectMessage(context.Background(), "demo", input, actor); err != nil {
		t.Fatalf("exact 1 MiB encoded request was rejected: %v", err)
	}

	tooLarge := strings.Repeat("x", maxBytes)
	oversized := ProjectMessageInput{Body: &tooLarge}
	checks := []struct {
		name string
		call func() error
	}{
		{name: "root", call: func() error {
			_, err := client.SendProjectMessage(context.Background(), "demo", oversized, actor)
			return err
		}},
		{name: "reply", call: func() error {
			_, err := client.ReplyToProjectMessage(context.Background(), "demo", 1, oversized, actor)
			return err
		}},
		{name: "action", call: func() error {
			_, err := client.TakeProjectMessageAction(context.Background(), "demo", 1, oversized, actor)
			return err
		}},
	}
	for _, check := range checks {
		t.Run(check.name, func(t *testing.T) {
			if err := check.call(); err == nil || !strings.Contains(err.Error(), "exceeds 1 MiB") {
				t.Fatalf("oversized message error=%v", err)
			}
		})
	}
	if requests.Load() != 1 {
		t.Fatalf("oversized writes reached HTTP: requests=%d, want only the exact-boundary write", requests.Load())
	}
}

func assertNoProjectMessageOriginHeaders(t *testing.T, r *http.Request) {
	t.Helper()
	for name := range r.Header {
		if strings.HasPrefix(strings.ToLower(name), "x-agent-") {
			t.Errorf("read request unexpectedly included origin header %s", name)
		}
	}
}

func assertProjectMessageOriginHeaders(t *testing.T, r *http.Request, actor agent.Origin) {
	t.Helper()
	if r.Header.Get("X-Agent-Session-Id") != actor.SessionID || r.Header.Get("X-Agent-Instance-Id") != actor.InstanceID || r.Header.Get("X-Agent-Provider") != actor.Provider || r.Header.Get("X-Agent-OS") != actor.OS {
		t.Errorf("write origin headers do not match identity: %v", r.Header)
	}
	if r.Header.Get("X-Agent-Id") != "" {
		t.Errorf("write used legacy X-Agent-Id header: %q", r.Header.Get("X-Agent-Id"))
	}
}

func TestCallProjectMessageThreadValidatesSingleTextInOneRequest(t *testing.T) {
	var calls atomic.Int32
	thread := storage.ProjectMessageThread{
		Root:  storage.ProjectMessage{ID: 41, ProjectIdent: "tasks", Content: "full original"},
		State: "open", Replies: []storage.ProjectMessage{}, Confirmations: []storage.ProjectMessageConfirmation{},
	}
	encoded, err := json.Marshal(thread)
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodPost || r.URL.Path != "/v1/projects/tasks/conversations/conversation/tools" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		var request struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Name != "project_message_thread" || string(request.Arguments) != `{"id":41}` {
			t.Errorf("tool request=%+v err=%v", request, err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"content":[{"type":"text","text":%q}]}`, encoded)
	}))
	defer host.Close()
	client, err := New(host.URL, "tool-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	result, err := client.CallTaskTool(context.Background(), "tasks", "conversation", agent.Origin{}, "project_message_thread", json.RawMessage(`{"id":41}`))
	if err != nil || result.IsError || calls.Load() != 1 || len(result.Content) != 1 || !strings.Contains(result.Content[0].Text, "full original") {
		t.Fatalf("thread result=%+v err=%v requests=%d", result, err, calls.Load())
	}
}

func TestCallProjectMessageThreadRejectsMalformedSuccessfulResponses(t *testing.T) {
	valid := `{"root":{"id":41,"project_ident":"tasks","content":"root"},"state":"open","replies":[],"confirmations":[]}`
	for _, tc := range []struct {
		name  string
		body  string
		valid bool
	}{
		{name: "multiple text items", body: `{"content":[{"type":"text","text":` + fmt.Sprintf("%q", valid) + `},{"type":"text","text":"extra"}]}`},
		{name: "wrong ID", body: `{"content":[{"type":"text","text":"{\"root\":{\"id\":42,\"project_ident\":\"tasks\"},\"state\":\"open\",\"replies\":[],\"confirmations\":[]}"}]}`},
		{name: "wrong project", body: `{"content":[{"type":"text","text":"{\"root\":{\"id\":41,\"project_ident\":\"other\"},\"state\":\"open\",\"replies\":[],\"confirmations\":[]}"}]}`},
		{name: "valid error result", body: `{"isError":true,"content":[{"type":"text","text":"Project message not found in this project."}]}`, valid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.body))
			}))
			defer host.Close()
			client, err := New(host.URL, "tool-key", nil)
			if err != nil {
				t.Fatal(err)
			}
			result, err := client.CallTaskTool(context.Background(), "tasks", "conversation", agent.Origin{}, "project_message_thread", json.RawMessage(`{"id":41}`))
			if tc.valid {
				if err != nil || !result.IsError || calls.Load() != 1 {
					t.Fatalf("server tool error result=%+v err=%v calls=%d", result, err, calls.Load())
				}
			} else if err == nil || calls.Load() != 1 {
				t.Fatalf("malformed success accepted result=%+v err=%v calls=%d", result, err, calls.Load())
			}
		})
	}
}

func TestCallProjectMessageThreadRejectsInvalidLocalIDWithoutRequest(t *testing.T) {
	var calls atomic.Int32
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	defer host.Close()
	client, err := New(host.URL, "tool-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range []string{`{"id":0}`, `{"id":"41"}`, `{}`} {
		if _, err := client.CallTaskTool(context.Background(), "tasks", "conversation", agent.Origin{}, "project_message_thread", json.RawMessage(args)); err == nil {
			t.Errorf("accepted invalid local arguments %s", args)
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("sent requests for invalid local IDs: %d", calls.Load())
	}
}
