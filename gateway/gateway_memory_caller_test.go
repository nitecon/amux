package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nitecon/amux/auth"
	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/identity/agent"
)

func TestGatewayMemoryWritesRecordTheCaller(t *testing.T) {
	store, _ := taskAPI(t)
	actor, now := apiActor(), time.Now()
	slot := 1
	target, err := store.RegisterTarget(auth.WithEnrolledMachine(t.Context(), "owner-node"), "tasks",
		storage.TargetRegistration{Origin: *actor, Generation: actor.InstanceID, Slot: &slot}, now)
	if err != nil || target.Agent == nil {
		t.Fatalf("register agent: %+v %v", target, err)
	}
	if _, err := store.ReportPresenceWithPrincipal(t.Context(), storage.PresenceReport{
		Source: "memory-test", Sequence: 1, Agents: []storage.PresenceAgent{{ProjectIdent: "tasks", Origin: *actor}},
	}, now, "owner-node"); err != nil {
		t.Fatal(err)
	}
	api := newAPI(store, "fixture")
	mux := http.NewServeMux()
	api.registerGatewayMemoryReadRoutes(mux)
	api.registerFleetConversationRoutes(mux)
	request := func(method, path, machine string, origin *agent.Origin, conversation, body string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if machine != "" {
			ctx := auth.WithEnrolledMachine(r.Context(), machine)
			r = r.WithContext(context.WithValue(ctx, securePrincipalContextKey{}, &securePrincipal{NodeID: machine, role: "client"}))
		}
		if origin == nil {
			r.Header.Set("X-Agent-ID", "claimed-agent")
		} else {
			r.Header.Set("X-Agent-Session-Id", origin.SessionID)
			r.Header.Set("X-Agent-Instance-Id", origin.InstanceID)
			r.Header.Set("X-Agent-Provider", origin.Provider)
			r.Header.Set("X-Agent-OS", origin.OS)
		}
		if conversation != "" {
			r.Header.Set("X-Agent-Conversation-Id", conversation)
		}
		r.Header.Set("X-Agent-Hostname", "fixture-host")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	records := func(project string) map[string]storage.GatewayMemory {
		t.Helper()
		w := request(http.MethodGet, "/v1/projects/"+project+"/memories", "owner-node", nil, "", "")
		var listed memory.SearchResponse
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &listed) != nil {
			t.Fatalf("list %s: %d %s", project, w.Code, w.Body)
		}
		found := map[string]storage.GatewayMemory{}
		for _, record := range listed.Memories {
			if record.SourceAgentID == nil || record.SourceHostname == nil || *record.SourceHostname != "fixture-host" {
				t.Fatalf("record without a source: %+v", record)
			}
			found[record.Content] = record
		}
		return found
	}
	writer := func(project, content string) string {
		t.Helper()
		record, ok := records(project)[content]
		if !ok {
			return ""
		}
		return *record.SourceAgentID
	}
	push := func(machine string, origin *agent.Origin, conversation, content string) int {
		t.Helper()
		body := `{"memories":[{"content":"` + content + `","memory_type":"project"}]}`
		return request(http.MethodPost, "/v1/projects/tasks/memories/push", machine, origin, conversation, body).Code
	}

	// A plain terminal on the enrolled device is the human caller. A header
	// which only claims an agent ID does not change that.
	if code := push("owner-node", nil, "", "from the terminal"); code != http.StatusOK {
		t.Fatalf("human push: %d", code)
	}
	// The bound agent is recorded by its registered identity, in its own
	// project and in the global scope.
	if code := push("owner-node", actor, "", "from the agent"); code != http.StatusOK {
		t.Fatalf("agent push: %d", code)
	}
	document := `{"document":"---\ntype: \"Agent Memory/user\"\ntags: []\nx-agent-memory:\n  memory_type: \"user\"\n---\nglobal from the agent","enrich":true}`
	if w := request(http.MethodPost, "/v1/projects/"+memory.GlobalScopeIdent+"/memories/okf-create", "owner-node", actor, "", document); w.Code != http.StatusOK {
		t.Fatalf("agent global store: %d %s", w.Code, w.Body)
	}
	// Writes use the task execution check: another enrolled machine cannot
	// write as this agent, and neither can a stale instance on its own
	// machine. Reads by both are served as before.
	stale := *actor
	stale.InstanceID = "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
	if code := push("other-node", actor, "", "spoofed"); code != http.StatusConflict {
		t.Fatalf("push from another machine: %d", code)
	}
	if code := push("owner-node", &stale, "", "stale"); code != http.StatusConflict {
		t.Fatalf("push from a stale instance: %d", code)
	}
	for machine, origin := range map[string]*agent.Origin{"other-node": actor, "owner-node": &stale} {
		if w := request(http.MethodGet, "/v1/projects/tasks/memories", machine, origin, "", ""); w.Code != http.StatusOK {
			t.Fatalf("read by %s: %d %s", machine, w.Code, w.Body)
		}
	}
	partial := httptest.NewRequest(http.MethodGet, "/v1/projects/tasks/memories", nil)
	partial.Header.Set("X-Agent-Session-Id", actor.SessionID)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, partial)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("partial identity: %d %s", w.Code, w.Body)
	}

	// A fleet chat whose provider instance was rotated advertises no presence
	// for it. Naming its conversation fences the write to the chat's current
	// owner, as task tools do; without it, or after the chat rotates again,
	// the write is rejected.
	open := "/v1/projects/tasks/fleet-agents/" + target.Agent.ID + "/conversation"
	var chat storage.FleetConversation
	if w := request(http.MethodPost, open, "owner-node", nil, "", ""); w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &chat) != nil {
		t.Fatalf("open chat: %d %s", w.Code, w.Body)
	}
	reset := "/v1/projects/tasks/fleet-conversations/" + chat.ID + "/reset"
	if w := request(http.MethodPost, reset, "owner-node", nil, "", fmt.Sprintf(`{"generation":%d}`, chat.Generation)); w.Code != http.StatusNoContent {
		t.Fatalf("rotate chat: %d %s", w.Code, w.Body)
	}
	if w := request(http.MethodPost, open, "owner-node", nil, "", ""); w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &chat) != nil || chat.Owner.InstanceID == actor.InstanceID {
		t.Fatalf("reopen chat: %d %s", w.Code, w.Body)
	}
	rotated := chat.Owner
	if code := push("owner-node", &rotated, "", "chat without its conversation"); code != http.StatusConflict {
		t.Fatalf("rotated chat without a conversation: %d", code)
	}
	if code := push("owner-node", &rotated, chat.ID, "from the fleet chat"); code != http.StatusOK {
		t.Fatalf("rotated chat naming its conversation: %d", code)
	}
	if code := push("owner-node", &stale, chat.ID, "stale in the chat"); code != http.StatusConflict {
		t.Fatalf("stale instance naming the chat: %d", code)
	}
	// Live presence does not make an execution the owner of a conversation.
	if code := push("owner-node", actor, chat.ID, "present but not the chat owner"); code != http.StatusConflict {
		t.Fatalf("present non-owner naming the chat: %d", code)
	}
	// An admitted execution is validated again in the write transaction: once
	// the chat rotates, the previous owner can no longer commit.
	admitted := storage.WithActionExecution(auth.WithEnrolledMachine(t.Context(), "owner-node"), rotated, chat.ID)
	write := func() error {
		return store.WithGatewayMemoryTx(admitted, func(*storage.GatewayMemoryTx) error { return nil })
	}
	if err := write(); err != nil {
		t.Fatalf("current chat owner: %v", err)
	}
	if w := request(http.MethodPost, reset, "owner-node", nil, "", fmt.Sprintf(`{"generation":%d}`, chat.Generation)); w.Code != http.StatusNoContent {
		t.Fatalf("rotate chat again: %d %s", w.Code, w.Body)
	}
	if err := write(); !errors.Is(err, storage.ErrTaskOwnership) {
		t.Fatalf("previous chat owner after rotation: %v", err)
	}
	if code := push("owner-node", &rotated, chat.ID, "after the chat rotated"); code != http.StatusConflict {
		t.Fatalf("previous chat owner push: %d", code)
	}
	if w := request(http.MethodPost, "/v1/projects/tasks/memories/push", "owner-node", &rotated, "not-a-uuid", `{"memories":[]}`); w.Code != http.StatusBadRequest {
		t.Fatalf("malformed conversation: %d %s", w.Code, w.Body)
	}

	got := records("tasks")
	if len(got) != 3 || writer("tasks", "from the terminal") != "user" || writer("tasks", "from the agent") != target.Agent.ID || writer("tasks", "from the fleet chat") != target.Agent.ID {
		t.Fatalf("project records=%v, agent=%s", got, target.Agent.ID)
	}
	if got := records(memory.GlobalScopeIdent); len(got) != 1 || writer(memory.GlobalScopeIdent, "global from the agent") != target.Agent.ID {
		t.Fatalf("global records=%v, agent=%s", got, target.Agent.ID)
	}

	// A move is a change by its caller: the agent moving the human record
	// becomes its recorded writer.
	human := got["from the terminal"]
	body := fmt.Sprintf(`{"target_project":%q,"base_gateway_revision":%d}`, memory.GlobalScopeIdent, human.ServerRevision)
	if w := request(http.MethodPost, "/v1/projects/tasks/memories/"+human.ID+"/move", "owner-node", actor, "", body); w.Code != http.StatusOK {
		t.Fatalf("agent move: %d %s", w.Code, w.Body)
	}
	if got := writer(memory.GlobalScopeIdent, "from the terminal"); got != target.Agent.ID {
		t.Fatalf("writer after move=%q, agent=%s", got, target.Agent.ID)
	}
}
