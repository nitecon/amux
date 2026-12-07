package mcp

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	client "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/identity/agent"
	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/worker"
)

func TestNativeMemorySearchWithoutHelperUsesBoundGateway(t *testing.T) {
	t.Setenv("AMUX_BUNDLED_DIR", t.TempDir())
	calls := 0
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != http.MethodPost || r.URL.Path != "/v1/projects/stable-project/memories/search" || r.Header.Get("Authorization") != "Bearer test-key" {
			t.Errorf("unexpected gateway request %s %s", r.Method, r.URL.Path)
		}
		var request memory.RetrievalRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Query != "conventions" || request.Limit != 3 {
			t.Errorf("retrieval request=%+v err=%v", request, err)
		}
		_, _ = w.Write([]byte(`{"project_ident":"stable-project","model_identity":"test-model","results":[{"memory":{"id":"prior-id","project_ident":"another-project","content":"prior-art lesson"},"score":0.5}]}`))
	}))
	defer host.Close()
	api, err := client.New(host.URL, "test-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	catalog := mcpTools(t.Context(), api, worker.HandoffBinding{Project: "stable-project", Directory: directory, Owner: agent.Origin{Provider: "codex"}}, directory, "", nil, false)
	found := false
	for _, tool := range catalog.tools {
		found = found || tool.Name == "memory_search"
	}
	if !found {
		t.Fatal("native memory_search missing without helpers")
	}
	result, err := catalog.call(t.Context(), "memory_search", json.RawMessage(`{"query":"conventions","limit":"3"}`))
	if err != nil || result.IsError || len(result.Content) != 1 || !strings.Contains(result.Content[0].Text, "prior-art lesson") || !strings.Contains(result.Content[0].Text, "another-project") {
		t.Fatalf("native search=%+v err=%v", result, err)
	}
	for _, args := range []string{`{"query":"conventions","limit":"bad"}`, `{"query":"conventions","limit":"101"}`, `{}`} {
		result, err := catalog.call(t.Context(), "memory_search", json.RawMessage(args))
		if err != nil || !result.IsError {
			t.Fatalf("bad arguments %s: %+v %v", args, result, err)
		}
	}
	if calls != 1 {
		t.Fatalf("gateway calls=%d, want exactly one valid search", calls)
	}
}
