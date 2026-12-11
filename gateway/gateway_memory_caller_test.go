package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nitecon/amux/auth"
	"github.com/nitecon/amux/identity/agent"
	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/storage"
)

func TestGatewayMemoryWritesRecordTheCaller(t *testing.T) {
	store, _ := taskAPI(t)
	actor := apiActor()
	slot := 1
	target, err := store.RegisterTarget(auth.WithEnrolledMachine(t.Context(), "owner-node"), "tasks",
		storage.TargetRegistration{Origin: *actor, Generation: actor.InstanceID, Slot: &slot}, time.Now())
	if err != nil || target.Agent == nil {
		t.Fatalf("register agent: %+v %v", target, err)
	}
	mux := http.NewServeMux()
	newAPI(store, "fixture").registerGatewayMemoryReadRoutes(mux)
	request := func(method, path, machine string, origin *agent.Origin, body string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if machine != "" {
			r = r.WithContext(auth.WithEnrolledMachine(r.Context(), machine))
		}
		if origin == nil {
			r.Header.Set("X-Agent-ID", "claimed-agent")
		}
		if origin != nil {
			r.Header.Set("X-Agent-Session-Id", origin.SessionID)
			r.Header.Set("X-Agent-Instance-Id", origin.InstanceID)
			r.Header.Set("X-Agent-Provider", origin.Provider)
			r.Header.Set("X-Agent-OS", origin.OS)
		}
		r.Header.Set("X-Agent-Hostname", "fixture-host")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	sources := func(project string) map[string]string {
		t.Helper()
		w := request(http.MethodGet, "/v1/projects/"+project+"/memories", "owner-node", nil, "")
		var listed memory.SearchResponse
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &listed) != nil {
			t.Fatalf("list %s: %d %s", project, w.Code, w.Body)
		}
		found := map[string]string{}
		for _, record := range listed.Memories {
			if record.SourceAgentID == nil || record.SourceHostname == nil || *record.SourceHostname != "fixture-host" {
				t.Fatalf("record without a source: %+v", record)
			}
			found[record.Content] = *record.SourceAgentID
		}
		return found
	}
	push := func(content string) string {
		return `{"memories":[{"content":"` + content + `","memory_type":"project"}]}`
	}

	// A plain terminal on the enrolled device is the human caller. A header
	// which only claims an agent ID does not change that.
	human := request(http.MethodPost, "/v1/projects/tasks/memories/push", "owner-node", nil, push("from the terminal"))
	if human.Code != http.StatusOK {
		t.Fatalf("human push: %d %s", human.Code, human.Body)
	}
	// The bound agent is recorded by its registered identity, in its own
	// project and in the global scope.
	if w := request(http.MethodPost, "/v1/projects/tasks/memories/push", "owner-node", actor, push("from the agent")); w.Code != http.StatusOK {
		t.Fatalf("agent push: %d %s", w.Code, w.Body)
	}
	document := `{"document":"---\ntype: \"Agent Memory/user\"\ntags: []\nx-agent-memory:\n  memory_type: \"user\"\n---\nglobal from the agent","enrich":true}`
	if w := request(http.MethodPost, "/v1/projects/"+memory.GlobalScopeIdent+"/memories/okf-create", "owner-node", actor, document); w.Code != http.StatusOK {
		t.Fatalf("agent global store: %d %s", w.Code, w.Body)
	}
	// Another enrolled machine cannot write as this agent, but its reads are
	// served as before.
	if w := request(http.MethodPost, "/v1/projects/tasks/memories/push", "other-node", actor, push("spoofed")); w.Code != http.StatusConflict {
		t.Fatalf("spoofed push: %d %s", w.Code, w.Body)
	}
	if w := request(http.MethodGet, "/v1/projects/tasks/memories", "other-node", actor, ""); w.Code != http.StatusOK {
		t.Fatalf("read with a foreign session: %d %s", w.Code, w.Body)
	}
	partial := httptest.NewRequest(http.MethodGet, "/v1/projects/tasks/memories", nil)
	partial.Header.Set("X-Agent-Session-Id", actor.SessionID)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, partial)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("partial identity: %d %s", w.Code, w.Body)
	}

	got := sources("tasks")
	if len(got) != 2 || got["from the terminal"] != "user" || got["from the agent"] != target.Agent.ID {
		t.Fatalf("project sources=%v, agent=%s", got, target.Agent.ID)
	}
	if got := sources(memory.GlobalScopeIdent); len(got) != 1 || got["global from the agent"] != target.Agent.ID {
		t.Fatalf("global sources=%v, agent=%s", got, target.Agent.ID)
	}
}
