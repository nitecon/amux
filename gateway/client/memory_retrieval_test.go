package client

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nitecon/amux/memory"
)

func TestMemoryRebuildUsesCallerCancellation(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/projects/demo/memories/rebuild" || r.Header.Get("Authorization") != "Bearer key" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		close(started)
		<-release
	}))
	defer host.Close()
	defer close(release)
	client, err := New(host.URL, "key", &http.Client{Timeout: time.Nanosecond})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := client.RebuildMemorySearch(ctx, "demo")
		done <- err
	}()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("request finished before cancellation: %v", err)
	case <-ctx.Done():
		t.Fatal("request never reached server")
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("rebuild error: %v", err)
	}
	if client.http.Timeout != time.Nanosecond {
		t.Fatalf("shared client timeout changed: %v", client.http.Timeout)
	}
}

func TestMemoryRetrievalErrorsAreAllowlistedAndRedacted(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		status     int
		rebuild    bool
		want       error
		guidance   string
	}{
		{"incomplete", "memory_search_index_incomplete", 503, false, memory.ErrSearchIndexIncomplete, "rebuild"},
		{"unavailable", "memory_search_unavailable", 503, true, memory.ErrSearchUnavailable, "models"},
		{"oversize", "memory_search_response_too_large", 400, false, ErrResponseTooLarge, "reduce the result limit"},
		{"unknown", "private-secret", 503, false, nil, ""},
		{"wrong status", "memory_search_index_incomplete", 400, false, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(`{"code":"` + tc.code + `","error":"private-secret"}`))
			}))
			defer host.Close()
			client, err := New(host.URL, "key", nil)
			if err != nil {
				t.Fatal(err)
			}
			if tc.rebuild {
				_, err = client.RebuildMemorySearch(t.Context(), "demo")
			} else {
				_, err = client.RetrieveMemories(t.Context(), "demo", memory.RetrievalRequest{})
			}
			var status *HTTPError
			if !errors.As(err, &status) || status.Status != tc.status || Retryable(err) != (tc.status == 503) {
				t.Fatalf("status/retryability: %v", err)
			}
			if tc.want != nil && (!errors.Is(err, tc.want) || !strings.Contains(err.Error(), tc.guidance)) {
				t.Fatalf("missing actionable error: %v", err)
			}
			if strings.Contains(err.Error(), "private-secret") || (tc.want == nil && status.Code != "") {
				t.Fatalf("untrusted response exposed: %v (%+v)", err, status)
			}
		})
	}
}

func TestMemoryRetrievalRejectsInvalidRequestBeforeNetwork(t *testing.T) {
	client, err := New("http://127.0.0.1:1", "key", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.RetrieveMemories(t.Context(), "demo", memory.RetrievalRequest{Limit: 101}); !errors.Is(err, memory.ErrSearchRequest) {
		t.Fatalf("invalid request error: %v", err)
	}
	if _, err := client.RetrieveMemories(t.Context(), " \t", memory.RetrievalRequest{}); !errors.Is(err, ErrInvalidMemoryProject) {
		t.Fatalf("invalid project error: %v", err)
	}
}
