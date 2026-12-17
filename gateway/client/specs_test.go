package client

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nitecon/amux/worker/identity/agent"
)

func TestSpecMutationMalformedReceiptIsUncertainAndNotRetried(t *testing.T) {
	var calls atomic.Int32
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(`{"data":{},"provenance":{"secret":"do-not-expose"}}`))
	}))
	defer host.Close()
	c, err := New(host.URL, "key", nil)
	if err != nil {
		t.Fatal(err)
	}
	actor := agent.Origin{SessionID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", InstanceID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", Provider: "codex", OS: "linux"}
	_, err = c.ImportSpec(context.Background(), "demo", actor, SpecImportInput{Title: "spec", Manifest: []byte(`{}`)}, ArtifactMutationOptions{})
	if err == nil || !strings.Contains(err.Error(), "inspect") || strings.Contains(err.Error(), "do-not-expose") || calls.Load() != 1 {
		t.Fatalf("error=%v calls=%d", err, calls.Load())
	}
	if errors.Is(err, ErrUnavailable) {
		t.Fatal("malformed receipt reported as transport failure")
	}
}
