package amuxruntime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/identity/agent"
)

func TestGatewayMessagesListAndGetSendNoNativeHeaders(t *testing.T) {
	var requests atomic.Int32
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("Authorization") != "Bearer read-key" {
			t.Errorf("authorization=%q", r.Header.Get("Authorization"))
		}
		if r.Header.Get("X-Agent-Session-Id") != "" || r.Header.Get("X-Agent-Instance-Id") != "" {
			t.Errorf("read request carried native identity: %v", r.Header)
		}
		switch r.URL.Path {
		case "/v1/projects/demo/messages":
			if r.Method != http.MethodGet || r.URL.Query().Get("state") != "all" || r.URL.Query().Get("limit") != "2" || r.URL.Query().Get("offset") != "5" {
				t.Errorf("list request=%s %s", r.Method, r.URL.RequestURI())
			}
			_, _ = fmt.Fprint(w, `{"threads":[],"counts":{"human_open":0,"agent_open":0,"alerts_open":0,"system_open":0,"resolved":0}}`)
		case "/v1/projects/target/messages/42/thread":
			if r.Method != http.MethodGet || r.URL.RawQuery != "" {
				t.Errorf("get request=%s %s", r.Method, r.URL.RequestURI())
			}
			_, _ = fmt.Fprint(w, `{"root":{"id":42,"project_ident":"target","source":"user","content":"handoff","sent_at":1},"state":"open","replies":[],"confirmations":[]}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.RequestURI())
			http.NotFound(w, r)
		}
	}))
	defer host.Close()
	client, err := gatewayclient.New(host.URL, "read-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	limit := uint64(2)
	if _, err := client.ListProjectMessageThreads(context.Background(), "demo", gatewayclient.ProjectMessageListQuery{State: "all", Limit: &limit, Offset: 5}); err != nil {
		t.Fatal(err)
	}
	thread, err := client.GetProjectMessageThread(context.Background(), "target", 42)
	if err != nil || thread.Root.ID != 42 {
		t.Fatalf("thread=%+v err=%v", thread, err)
	}
	if requests.Load() != 2 {
		t.Fatalf("requests=%d, want two reads", requests.Load())
	}
}

func TestGatewayMessagesSendUsesOriginLiteralBodyAndDoesNotRetry(t *testing.T) {
	var requests atomic.Int32
	var posted []string
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call := requests.Add(1)
		if r.Method != http.MethodPost || r.URL.Path != "/v1/projects/remote-project/messages" {
			t.Errorf("send request=%s %s", r.Method, r.URL.RequestURI())
		}
		if r.Header.Get("Authorization") != "Bearer selected-key" || r.Header.Get("X-Agent-Session-Id") != "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa" || r.Header.Get("X-Agent-Instance-Id") != "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb" || r.Header.Get("X-Agent-Provider") != "claude" || r.Header.Get("X-Agent-OS") != "linux" {
			t.Errorf("send headers=%v", r.Header)
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode send body: %v", err)
		}
		posted = append(posted, body["body"].(string))
		switch call {
		case 1:
			if body["subject"] != "Review" {
				t.Errorf("subject=%v", body["subject"])
			}
			_, _ = fmt.Fprint(w, `{"message_id":81,"external_message_id":"external-81"}`)
		case 2:
			if _, exists := body["subject"]; exists {
				t.Errorf("unexpected subject: %v", body["subject"])
			}
			_, _ = fmt.Fprint(w, `{"message_id":82,"external_message_id":"external-82"}`)
		case 3:
			http.Error(w, "publication failed", http.StatusServiceUnavailable)
		default:
			t.Errorf("unexpected publication retry %d", call)
		}
	}))
	defer host.Close()
	client, err := gatewayclient.New(host.URL, "selected-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	origin := agent.Origin{SessionID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", InstanceID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", Provider: "claude", OS: "linux"}
	send := func(body string, subject *string) error {
		_, err := client.SendProjectMessage(context.Background(), "remote-project", gatewayclient.ProjectMessageInput{Body: &body, Subject: subject}, origin)
		return err
	}
	firstBody := "handoff\nUnicode: λ; shell $(not executed)"
	subject := "Review"
	if err := send(firstBody, &subject); err != nil {
		t.Fatal(err)
	}
	if err := send("--help", nil); err != nil {
		t.Fatalf("literal --help send: %v", err)
	}
	var responseError *gatewayclient.HTTPError
	if err := send("-h", nil); !errors.As(err, &responseError) || responseError.Status != http.StatusServiceUnavailable || !strings.Contains(err.Error(), "503") {
		t.Fatalf("publication error=%v, want one HTTP 503", err)
	}
	if requests.Load() != 3 || len(posted) != 3 || posted[0] != firstBody || posted[1] != "--help" || posted[2] != "-h" {
		t.Fatalf("requests=%d posted=%q", requests.Load(), posted)
	}
}

func TestGatewayMessagesReadFailureReturnsHTTPErrorWithoutRetry(t *testing.T) {
	var requests atomic.Int32
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.Error(w, "synthetic unavailable", http.StatusServiceUnavailable)
	}))
	defer host.Close()
	client, err := gatewayclient.New(host.URL, "synthetic-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	list, err := client.ListProjectMessageThreads(context.Background(), "demo", gatewayclient.ProjectMessageListQuery{State: "all"})
	var responseError *gatewayclient.HTTPError
	if !errors.As(err, &responseError) || responseError.Status != http.StatusServiceUnavailable || list != nil {
		t.Fatalf("read failure: list=%v err=%v", list, err)
	}
	if requests.Load() != 1 {
		t.Fatalf("failed read retried: requests=%d", requests.Load())
	}
}
