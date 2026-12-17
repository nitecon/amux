package client

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestArtifactCommentUncertainNoRetryAndNoSecretLeak(t *testing.T) {
	for _, body := range []string{`{}`, `{"data":{"comment_id":"c","artifact_id":"foreign"},"provenance":{"idempotency_key":"one","replay":false,"generated_resources":{"comment_id":"c"}}}`, `{"data":{"comment_id":"c","artifact_id":"opaque-id"},"provenance":{"idempotency_key":"one","replay":false,"generated_resources":{"comment_id":"c"}}}`, `not-json secret-body`} {
		t.Run(body, func(t *testing.T) {
			actor := projectMessageActor()
			var calls atomic.Int32
			host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.URL.Path != "/v1/projects/demo/artifacts/opaque-id/comments" || r.Header.Get("X-Agent-Id") != actor.SessionID || r.Header.Get("X-Agent-Session-Id") != actor.SessionID || r.Header.Get("X-Agent-Instance-Id") != actor.InstanceID || r.Header.Get("X-Agent-System") != "codex" || r.Header.Get("X-Agent-Project") != "demo" || r.Header.Get("X-Agent-Scopes") != "comment.write" || r.Header.Get("Idempotency-Key") != "one" || r.Header.Get("Authorization") != "Bearer secret-key" {
					t.Error("incorrect bound artifact headers")
				}
				_, _ = fmt.Fprint(w, body)
			}))
			defer host.Close()
			c, err := New(host.URL, "secret-key", nil)
			if err != nil {
				t.Fatal(err)
			}
			_, err = c.AddArtifactComment(context.Background(), " DEMO ", "opaque-id", actor, ArtifactCommentInput{TargetKind: "artifact", TargetID: "opaque-id", Body: "hello"}, ArtifactMutationOptions{IdempotencyKey: "one"})
			if err == nil || !strings.Contains(err.Error(), "inspect") || strings.Contains(err.Error(), "secret-body") || strings.Contains(err.Error(), "secret-key") || calls.Load() != 1 {
				t.Fatalf("error=%v calls=%d", err, calls.Load())
			}
		})
	}
}

func TestArtifactReadAcceptsOpaqueScopedIdentifiers(t *testing.T) {
	actor := projectMessageActor()
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/projects/demo/artifacts/artifact-rust" || r.Header.Get("X-Agent-Scopes") != "artifact.read" || r.Header.Get("X-Agent-Project") != "demo" {
			t.Errorf("wrong scoped read request")
		}
		_, _ = fmt.Fprint(w, `{"data":{"artifact":{"artifact_id":"artifact-rust","project_ident":"demo"},"current_version":{"artifact_id":"artifact-rust","artifact_version_id":"version-rust"},"accepted_version":null},"chunking_status":{"status":"none","failed_addresses":[]}}`)
	}))
	defer host.Close()
	c, err := New(host.URL, "fixture-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.GetArtifact(context.Background(), "demo", "artifact-rust", actor)
	if err != nil || got.Data.CurrentVersion == nil || got.Data.CurrentVersion.ArtifactVersionID != "version-rust" {
		t.Fatalf("opaque artifact=%+v error=%v", got, err)
	}
}

func TestArtifactCommentMutationRetainsRawAndExcludesItFromMarshal(t *testing.T) {
	raw := []byte(`{"data":{"comment_id":"c"},"provenance":{"extra":9007199254740993}}`)
	var result ArtifactCommentMutation
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}
	saved := append([]byte(nil), result.Raw...)
	raw[0] = 'x'
	if !bytes.Equal(result.Raw, saved) {
		t.Fatal("raw response was not copied")
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(encoded, []byte(`"Raw"`)) || bytes.Contains(encoded, []byte(`"extra"`)) {
		t.Fatalf("raw response leaked into wire output: %s", encoded)
	}
}
