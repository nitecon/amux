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

func TestBoundPatternMethodsRejectMissingOriginBeforeRequest(t *testing.T) {
	var calls atomic.Int32
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer host.Close()
	c, err := New(host.URL, "key", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.GetPattern(context.Background(), agent.Origin{}, "test"); err == nil {
		t.Fatal("get accepted empty origin")
	}
	if _, err = c.CreatePattern(context.Background(), agent.Origin{}, PatternCreate{Title: "a", Body: "b"}); err == nil {
		t.Fatal("create accepted empty origin")
	}
	if _, err = c.UpdatePattern(context.Background(), agent.Origin{}, "test", PatternUpdate{}); err == nil {
		t.Fatal("update accepted empty origin")
	}
	if calls.Load() != 0 {
		t.Fatalf("requests with empty origin: %d", calls.Load())
	}
}

func TestPatternCreateUncertainNeverRetries(t *testing.T) {
	actor := projectMessageActor()
	for _, body := range []string{`{}`, `{"id":"opaque","slug":"fixture","author":"foreign"}`, `secret-response-not-json`} {
		t.Run(body, func(t *testing.T) {
			var calls atomic.Int32
			host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method != http.MethodPost || r.URL.Path != "/v1/patterns" || r.Header.Get("Authorization") != "Bearer secret-key" || r.Header.Get("X-Agent-Id") != actor.SessionID || r.Header.Get("X-Agent-Session-Id") != actor.SessionID || r.Header.Get("X-Agent-Instance-Id") != actor.InstanceID {
					t.Error("incorrect native pattern binding")
				}
				_, _ = fmt.Fprint(w, body)
			}))
			defer host.Close()
			c, err := New(host.URL, "secret-key", nil)
			if err != nil {
				t.Fatal(err)
			}
			_, err = c.CreatePattern(context.Background(), actor, PatternCreate{Title: "x", Body: "y", Version: "draft", State: "active"})
			if err == nil || !strings.Contains(err.Error(), "inspect") || strings.Contains(err.Error(), "secret-key") || strings.Contains(err.Error(), "secret-response") || calls.Load() != 1 {
				t.Fatalf("err=%v calls=%d", err, calls.Load())
			}
		})
	}
}

func TestPatternUpdateUncertainDoesNotRetry(t *testing.T) {
	actor := projectMessageActor()
	var gets, patches atomic.Int32
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			gets.Add(1)
			_, _ = fmt.Fprint(w, `{"id":"opaque-id","slug":"slug","author":"someone"}`)
		case http.MethodPatch:
			patches.Add(1)
			_, _ = fmt.Fprint(w, `{"id":"foreign","slug":"slug"}`)
		default:
			t.Errorf("unexpected request %s", r.Method)
		}
	}))
	defer host.Close()
	c, err := New(host.URL, "secret-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.UpdatePattern(context.Background(), actor, "slug", PatternUpdate{})
	if err == nil || !strings.Contains(err.Error(), "inspect") || gets.Load() != 1 || patches.Load() != 1 {
		t.Fatalf("err=%v reads=%d writes=%d", err, gets.Load(), patches.Load())
	}
}
