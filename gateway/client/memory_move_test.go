package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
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
