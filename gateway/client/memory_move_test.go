package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/nitecon/amux/memory"
)

func TestMoveMemoryUsesExplicitScopedRouteAndValidatesReceipt(t *testing.T) {
	const id = "a36b4afa-be55-4436-8449-a9bb94df2372"
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/projects/alpha/memories/"+id+"/move" {
			t.Errorf("request = %s %s", r.Method, r.URL.RequestURI())
		}
		if r.Header.Get("Authorization") != "Bearer move-key" {
			t.Errorf("Authorization = %q", r.Header.Get("Authorization"))
		}
		var request memory.MoveRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.TargetProject != "beta" || request.BaseRevision != 7 {
			t.Errorf("move request = %+v err=%v", request, err)
		}
		_, _ = fmt.Fprintf(w, `{"action":"moved","gateway_memory_id":%q,"source_project":"alpha","project_ident":"beta","source_revision":8,"server_revision":3}`, id)
	}))
	defer host.Close()
	client, err := New(host.URL, "move-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	result, err := client.MoveMemory(context.Background(), "alpha", id, "beta", 7)
	if err != nil || result.Action != "moved" || result.ServerRevision != 3 || result.SourceRevision != 8 {
		t.Fatalf("move receipt=%+v err=%v", result, err)
	}
}

func TestMoveMemoryRejectsInvalidArgumentsAndMalformedReceipt(t *testing.T) {
	called := false
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		_, _ = fmt.Fprint(w, `{"action":"moved","gateway_memory_id":"wrong","source_project":"alpha","project_ident":"beta","source_revision":1,"server_revision":1}`)
	}))
	defer host.Close()
	client, err := New(host.URL, "move-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.MoveMemory(context.Background(), " alpha", "a36b4afa-be55-4436-8449-a9bb94df2372", "beta", 1); err == nil || called {
		t.Fatal("noncanonical source scope reached transport")
	}
	if _, err := client.MoveMemory(context.Background(), "alpha", "a36b4afa-be55-4436-8449-a9bb94df2372", "beta", 1); err == nil {
		t.Fatal("malformed receipt was accepted")
	}
}

func TestMoveMemoryScopeValidatesRequestAndReceiptWithoutRetry(t *testing.T) {
	var calls atomic.Int64
	var malformed atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodPost || r.URL.Path != "/v1/projects/alpha/memories/move" {
			t.Errorf("route=%s %s", r.Method, r.URL.Path)
		}
		var req memory.MoveScopeRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.TargetProject != "beta" || req.BaseRevision != 7 || req.Apply {
			t.Errorf("request=%+v err=%v", req, err)
		}
		id := "a36b4afa-be55-4436-8449-a9bb94df2372"
		if malformed.Load() {
			id = "bad"
		}
		_ = json.NewEncoder(w).Encode(memory.MoveScopeResponse{SourceProject: "alpha", ProjectIdent: "beta", DryRun: true, SourceRevision: 7, Count: 1, Items: []memory.MoveScopeItem{{GatewayMemoryID: id}}})
	}))
	defer server.Close()
	c, err := New(server.URL, "key", nil)
	if err != nil {
		t.Fatal(err)
	}
	request := memory.MoveScopeRequest{TargetProject: "beta", BaseRevision: 7}
	if _, err := c.MoveMemoryScope(t.Context(), " alpha", request); err == nil || calls.Load() != 0 {
		t.Fatalf("invalid input err=%v calls=%d", err, calls.Load())
	}
	result, err := c.MoveMemoryScope(context.Background(), "alpha", request)
	if err != nil || result.Count != 1 || !result.DryRun {
		t.Fatalf("preview=%+v err=%v", result, err)
	}
	malformed.Store(true)
	if _, err := c.MoveMemoryScope(context.Background(), "alpha", request); err == nil || calls.Load() != 2 {
		t.Fatalf("malformed err=%v calls=%d", err, calls.Load())
	}
}

func TestMoveMemoryScopeChecksExactSourceClock(t *testing.T) {
	for _, tc := range []struct {
		name      string
		apply     bool
		revision  int64
		wantError bool
	}{
		{"preview_changed_clock", false, 8, true},
		{"apply_unchanged_clock", true, 7, true},
		{"apply_one_increment", true, 8, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				item := memory.MoveScopeItem{GatewayMemoryID: "a36b4afa-be55-4436-8449-a9bb94df2372"}
				if tc.apply {
					item.ServerRevision = 3
				}
				_ = json.NewEncoder(w).Encode(memory.MoveScopeResponse{SourceProject: "alpha", ProjectIdent: "beta", DryRun: !tc.apply, SourceRevision: tc.revision, Count: 1, Items: []memory.MoveScopeItem{item}})
			}))
			defer server.Close()
			client, err := New(server.URL, "key", nil)
			if err != nil {
				t.Fatal(err)
			}
			_, err = client.MoveMemoryScope(t.Context(), "alpha", memory.MoveScopeRequest{TargetProject: "beta", BaseRevision: 7, Apply: tc.apply})
			if (err != nil) != tc.wantError || calls.Load() != 1 {
				t.Fatalf("err=%v calls=%d", err, calls.Load())
			}
		})
	}
}
