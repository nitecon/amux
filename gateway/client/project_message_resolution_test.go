package client

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nitecon/amux/worker/identity/agent"
)

func TestResolveProjectMessageHeadersAndReceipt(t *testing.T) {
	actor := projectMessageActor()
	rawActor := actor
	rawActor.SessionID = strings.ToUpper(actor.SessionID)
	rawActor.InstanceID = strings.ToUpper(actor.InstanceID)
	for _, tc := range []struct {
		body string
		want bool
	}{{`{"changed":true}`, true}, {`{"changed":false}`, false}} {
		t.Run(tc.body, func(t *testing.T) {
			var calls atomic.Int32
			host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method != http.MethodPost || r.URL.Path != "/v1/projects/demo/messages/42/resolve" || r.ContentLength != 0 {
					t.Errorf("request %s %s length %d", r.Method, r.URL.Path, r.ContentLength)
				}
				if r.Header.Get("Authorization") != "Bearer fixture-key" || r.Header.Get("X-Agent-Id") != actor.SessionID || r.Header.Get("X-Agent-Session-Id") != actor.SessionID || r.Header.Get("X-Agent-Instance-Id") != actor.InstanceID || r.Header.Get("X-Agent-Provider") != actor.Provider || r.Header.Get("X-Agent-OS") != actor.OS {
					t.Errorf("incorrect auth or identity headers")
				}
				_, _ = fmt.Fprint(w, tc.body)
			}))
			defer host.Close()
			c, err := New(host.URL, "fixture-key", nil)
			if err != nil {
				t.Fatal(err)
			}
			got, err := c.ResolveProjectMessage(context.Background(), " DeMo ", 42, rawActor)
			if err != nil || got != tc.want || calls.Load() != 1 {
				t.Fatalf("changed=%v err=%v calls=%d", got, err, calls.Load())
			}
		})
	}
}

func TestResolveProjectMessageRejectsInvalidInputBeforeRequest(t *testing.T) {
	var calls atomic.Int32
	host := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer host.Close()
	c, err := New(host.URL, "fixture-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	actor := projectMessageActor()
	for _, tc := range []struct {
		project string
		id      int64
		origin  agent.Origin
	}{{" ", 42, actor}, {"demo", 0, actor}, {"demo", -1, actor}, {"demo", 42, agent.Origin{}}} {
		if _, err := c.ResolveProjectMessage(context.Background(), tc.project, tc.id, tc.origin); err == nil {
			t.Fatalf("accepted invalid input %+v", tc)
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("invalid input issued %d requests", calls.Load())
	}
}

func TestResolveProjectMessageUncertainOutcomeNeverRetries(t *testing.T) {
	for _, tc := range []struct {
		body   string
		status int
	}{{`{}`, 200}, {`{"changed":null}`, 200}, {`{"changed":"true"}`, 200}, {`not-json secret-server-body`, 200}, {`secret-server-body`, 503}} {
		t.Run(tc.body, func(t *testing.T) {
			var calls atomic.Int32
			host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.WriteHeader(tc.status)
				_, _ = fmt.Fprint(w, tc.body)
			}))
			defer host.Close()
			c, err := New(host.URL, "fixture-key", nil)
			if err != nil {
				t.Fatal(err)
			}
			_, err = c.ResolveProjectMessage(context.Background(), "demo", 42, projectMessageActor())
			if err == nil || !strings.Contains(err.Error(), "inspect") || strings.Contains(err.Error(), "secret-server-body") || strings.Contains(err.Error(), "fixture-key") || calls.Load() != 1 {
				t.Fatalf("outcome err=%v calls=%d", err, calls.Load())
			}
		})
	}
}
