package client

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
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
