package client

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestDesignReviewCreateUncertainNeverRetries(t *testing.T) {
	for _, body := range []string{`{}`, `{"data":{"artifact":{"artifact_id":"review","project_ident":"foreign","kind":"design_review"}},"provenance":{"idempotency_key":"key","replay":false}}`, `not-json secret-response`} {
		t.Run(body, func(t *testing.T) {
			actor := projectMessageActor()
			var count atomic.Int32
			host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				count.Add(1)
				if r.URL.Path != "/v1/projects/demo/design-reviews" || r.Header.Get("X-Agent-Id") != actor.SessionID || r.Header.Get("X-Agent-Session-Id") != actor.SessionID || r.Header.Get("X-Agent-Instance-Id") != actor.InstanceID || r.Header.Get("X-Agent-System") != "codex" || r.Header.Get("X-Agent-Project") != "demo" || r.Header.Get("X-Agent-Scopes") != "artifact.write artifact_version.create" || r.Header.Get("Idempotency-Key") != "key" {
					t.Error("incorrect review binding headers")
				}
				_, _ = fmt.Fprint(w, body)
			}))
			defer host.Close()
			c, err := New(host.URL, "secret-key", nil)
			if err != nil {
				t.Fatal(err)
			}
			_, err = c.CreateDesignReview(context.Background(), " DEMO ", actor, ReviewCreateInput{Title: "test"}, ArtifactMutationOptions{IdempotencyKey: "key"})
			if err == nil || !strings.Contains(err.Error(), "inspect") || strings.Contains(err.Error(), "secret-response") || strings.Contains(err.Error(), "secret-key") || count.Load() != 1 {
				t.Fatalf("err=%v requests=%d", err, count.Load())
			}
		})
	}
}
