package client_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/identity/agent"
	"github.com/nitecon/amux/storage"
)

const (
	taskTestSession  = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	taskTestInstance = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	taskTestID       = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
)

func TestTaskClientStartedRequiresExactActiveNativeOwnerAndOnlyComments(t *testing.T) {
	for _, tc := range []struct {
		name, status string
		owner        *agent.Origin
		wantErr      bool
	}{
		{"exact active owner", "in_progress", &agent.Origin{SessionID: taskTestSession, InstanceID: taskTestInstance, Provider: "codex", OS: "linux"}, false},
		{"unowned", "todo", nil, true},
		{"other instance", "in_progress", &agent.Origin{SessionID: taskTestSession, InstanceID: "dddddddd-dddd-4ddd-8ddd-dddddddddddd", Provider: "codex", OS: "linux"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var writes atomic.Int32
			host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(storage.Task{ID: taskTestID, ProjectIdent: "demo", Status: tc.status, OwnerOrigin: tc.owner})
					return
				}
				if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/comments") {
					writes.Add(1)
					var body struct {
						Content    string `json:"content"`
						Author     string `json:"author"`
						AuthorType string `json:"author_type"`
					}
					_ = json.NewDecoder(r.Body).Decode(&body)
					if !strings.Contains(body.Content, "recorded as a comment, not an atomic gateway lifecycle transition") {
						t.Errorf("started comment = %q", body.Content)
					}
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(storage.TaskComment{ID: "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee", TaskID: taskTestID, Author: body.Author, AuthorType: body.AuthorType, Origin: tc.owner, Content: body.Content})
					return
				}
				t.Errorf("unexpected request %s %s", r.Method, r.URL)
				http.Error(w, "unexpected", http.StatusBadRequest)
			}))
			defer host.Close()
			client, err := gatewayclient.New(host.URL, "test-key", host.Client())
			if err != nil {
				t.Fatal(err)
			}
			actor := &agent.Origin{SessionID: taskTestSession, InstanceID: taskTestInstance, Provider: "codex", OS: "linux"}
			out, err := client.ReportTaskStarted(context.Background(), "demo", taskTestID, actor)
			if tc.wantErr {
				if err == nil || writes.Load() != 0 {
					t.Fatalf("error=%v writes=%d", err, writes.Load())
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if writes.Load() != 1 || !json.Valid(out) {
				t.Fatalf("writes=%d stdout=%q", writes.Load(), string(out))
			}
		})
	}
}

func TestTaskClientReleasePreflightsNativeOwner(t *testing.T) {
	actor := agent.Origin{SessionID: taskTestSession, InstanceID: taskTestInstance, Provider: "codex", OS: "linux"}
	for _, tc := range []struct {
		name       string
		status     string
		owner      *agent.Origin
		wantWrites int
	}{
		{name: "release unowned task", status: "todo", wantWrites: 0},
		{name: "release exact active owner", status: "in_progress", owner: &actor, wantWrites: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var methods []string
			host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				methods = append(methods, r.Method)
				w.Header().Set("Content-Type", "application/json")
				status := tc.status
				if r.Method == http.MethodPatch {
					status = "todo"
				}
				_ = json.NewEncoder(w).Encode(storage.Task{ID: taskTestID, ProjectIdent: "demo", Status: status, OwnerOrigin: tc.owner})
			}))
			defer host.Close()
			client, err := gatewayclient.New(host.URL, "test-key", host.Client())
			if err != nil {
				t.Fatal(err)
			}
			_, err = client.ReleaseTask(context.Background(), "demo", taskTestID, &actor, nil, nil)
			if tc.wantWrites == 0 {
				if err == nil || !strings.Contains(err.Error(), "exact owning execution") {
					t.Fatalf("error = %v", err)
				}
			} else if err != nil {
				t.Fatalf("run: %v", err)
			}
			if len(methods) != 1+tc.wantWrites || methods[0] != http.MethodGet {
				t.Fatalf("request methods = %v", methods)
			}
			if tc.wantWrites == 1 && methods[1] != http.MethodPatch {
				t.Fatalf("write method = %v", methods)
			}
		})
	}
}
