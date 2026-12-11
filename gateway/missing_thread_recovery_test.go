package gateway

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/nitecon/amux/auth"
	"github.com/nitecon/amux/storage"
)

func TestRestartMissingThreadRequiresOwningPrincipalAndExecution(t *testing.T) {
	s, _ := taskAPI(t)
	actor := apiActor()
	ctx := auth.WithPrincipal(t.Context(), "owner")
	task, err := s.InsertTask(ctx, storage.TaskInsert{Project: "tasks", Title: "recovery", Reporter: "user"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	thread, err := s.CreateConversationWithPrincipal(ctx, "tasks", task.ID, actor, nil, "owner")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.BindThreadSession(ctx, "tasks", thread.ID, "old", thread.Generation, actor, "owner"); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	newAPI(s, "task-key").registerConversationRoutes(mux)
	request := func(principal, instance string) *httptest.ResponseRecorder {
		body := fmt.Sprintf(`{"native_session_id":"old","generation":%d}`, thread.Generation)
		r := httptest.NewRequest(http.MethodPost, "/v1/projects/tasks/conversations/"+thread.ID+"/restart-missing-session", strings.NewReader(body))
		r.Header.Set("X-Agent-Session-Id", actor.SessionID)
		r.Header.Set("X-Agent-Instance-Id", instance)
		r.Header.Set("X-Agent-Provider", actor.Provider)
		r.Header.Set("X-Agent-OS", actor.OS)
		r = r.WithContext(auth.WithPrincipal(r.Context(), principal))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	for _, tc := range []struct{ principal, instance string }{{"other", actor.InstanceID}, {"owner", uuid.NewString()}} {
		if w := request(tc.principal, tc.instance); w.Code != http.StatusConflict {
			t.Fatalf("unowned restart accepted: %d %s", w.Code, w.Body)
		}
	}
	if w := request("owner", actor.InstanceID); w.Code != http.StatusOK {
		t.Fatalf("owner restart: %d %s", w.Code, w.Body)
	}
}
