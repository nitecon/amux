package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nitecon/amux/auth"
	"github.com/nitecon/amux/storage"
)

func TestFleetConversationRemoteOpeningKeepsHostAndResetScope(t *testing.T) {
	store, _ := taskAPI(t)
	now, actor := time.Now(), apiActor()
	ownerContext := auth.WithEnrolledMachine(t.Context(), "owner-node")
	slot := 0
	target, err := store.RegisterTarget(ownerContext, "tasks", storage.TargetRegistration{Origin: *actor, Generation: actor.InstanceID, Slot: &slot, Chat: true}, now)
	if err != nil || target.Agent == nil {
		t.Fatalf("register agent: %+v %v", target, err)
	}
	if _, err := store.ReportPresenceWithPrincipal(t.Context(), storage.PresenceReport{
		Source: "fleet-test", Sequence: 1, Agents: []storage.PresenceAgent{{ProjectIdent: "tasks", Origin: *actor}},
	}, now, "owner-node"); err != nil {
		t.Fatal(err)
	}
	a := newAPI(store, "fixture")
	mux := http.NewServeMux()
	a.registerFleetConversationRoutes(mux)
	request := func(method, path, principal, role string, body []byte) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(string(body)))
		if principal != "" {
			r = r.WithContext(context.WithValue(r.Context(), securePrincipalContextKey{}, &securePrincipal{NodeID: principal, role: role}))
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	open := "/v1/projects/tasks/fleet-agents/" + target.Agent.ID + "/conversation"
	for _, node := range []string{"owner-node", "mac-viewer"} {
		resp := request(http.MethodPost, open, node, "client", nil)
		var chat storage.FleetConversation
		if resp.Code != http.StatusOK || json.Unmarshal(resp.Body.Bytes(), &chat) != nil || chat.ID != target.Agent.ID || chat.Owner != *actor {
			t.Fatalf("%s got different agent thread: %d %s", node, resp.Code, resp.Body)
		}
	}
	reset := "/v1/projects/tasks/fleet-conversations/" + target.Agent.ID + "/reset"
	for _, check := range []struct {
		peer   string
		status int
	}{{"", 403}, {"mac-viewer", 409}, {"owner-node", 204}} {
		if resp := request(http.MethodPost, reset, check.peer, "client", []byte(`{"generation":1}`)); resp.Code != check.status {
			t.Fatalf("reset by %q: %d %s", check.peer, resp.Code, resp.Body)
		}
	}
	resp := request(http.MethodPost, open, "mac-viewer", "client", nil)
	var chat storage.FleetConversation
	if resp.Code != 200 || json.Unmarshal(resp.Body.Bytes(), &chat) != nil || chat.Generation != 2 || chat.Owner.SessionID != actor.SessionID || chat.Owner.InstanceID == actor.InstanceID {
		t.Fatalf("reset changed session host or left stale instance: %d %s", resp.Code, resp.Body)
	}
}
