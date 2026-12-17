package client

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nitecon/amux/gateway"
	"github.com/nitecon/amux/storage"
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

// This exercises an HTTP/1 lost acknowledgment; it does not establish the
// behavior of TLS or HTTP/2 transports.
func TestDesignReviewLostAcknowledgmentDoesNotReplay(t *testing.T) {
	ctx := t.Context()
	store, err := openGatewayClientFixture(ctx, filepath.Join(t.TempDir(), "gateway.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err = store.InsertProject(ctx, storage.Project{Ident: "demo", ChannelName: "internal", RoomID: "fixture-room", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	handler, err := gateway.NewHandler(store, "fixture-key")
	if err != nil {
		t.Fatal(err)
	}
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	var posts, committed, connections atomic.Int32
	var firstReused atomic.Bool
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/projects/demo/design-reviews" {
			handler.ServeHTTP(w, r)
			return
		}
		if r.Header.Get("Idempotency-Key") != "fixture-key" || r.ContentLength <= 0 {
			t.Errorf("mutation lost key or content length: key=%q length=%d", r.Header.Get("Idempotency-Key"), r.ContentLength)
		}
		if posts.Add(1) != 1 {
			handler.ServeHTTP(w, r)
			return
		}
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, r)
		response := recorder.Result()
		defer response.Body.Close()
		if response.StatusCode < 200 || response.StatusCode >= 300 {
			w.WriteHeader(response.StatusCode)
			_, _ = io.Copy(w, response.Body)
			return
		}
		committed.Store(int32(response.StatusCode))
		hijacker, ok := w.(http.Hijacker)
		if !ok {
			t.Error("server cannot hijack HTTP/1 connection")
			return
		}
		conn, _, err := hijacker.Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		_ = conn.Close()
	}))
	defer host.Close()
	c, err := New(host.URL, "fixture-key", host.Client())
	if err != nil {
		t.Fatal(err)
	}
	actor := projectMessageActor()
	if _, err = c.ListArtifacts(ctx, "demo", actor, storage.ArtifactFilters{}); err != nil {
		t.Fatal(err)
	}
	traced := httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
		if connections.Add(1) == 1 {
			firstReused.Store(info.Reused)
		}
	}})
	body := "synthetic design"
	_, err = c.CreateDesignReview(traced, "demo", actor, ReviewCreateInput{Title: "Lost acknowledgment fixture", Body: &body}, ArtifactMutationOptions{IdempotencyKey: "fixture-key"})
	records, readErr := store.SearchArtifacts(ctx, "demo", storage.ArtifactFilters{Kind: "design_review"})
	if readErr != nil {
		t.Fatal(readErr)
	}
	if !firstReused.Load() || committed.Load() < 200 || committed.Load() >= 300 {
		t.Fatalf("fixture did not drop a committed response on a reused connection: reused=%v status=%d", firstReused.Load(), committed.Load())
	}
	if err == nil || !strings.Contains(err.Error(), "inspect") || posts.Load() != 1 || len(records) != 1 {
		t.Fatalf("lost-ack result: err=%v posts=%d stored=%d connections=%d", err, posts.Load(), len(records), connections.Load())
	}
}
