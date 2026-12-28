package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/storage"
)

func TestGatewayMemoryMoveRouteCASAndScopeMembership(t *testing.T) {
	ctx := t.Context()
	store, err := openGatewayFixture(ctx, filepath.Join(t.TempDir(), "move.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for _, ident := range []string{"alpha", "beta"} {
		if err := store.InsertProject(ctx, storage.Project{Ident: ident, ChannelName: ident, Kind: "adhoc"}); err != nil {
			t.Fatal(err)
		}
	}
	handler := &Gateway{store: store}
	mux := http.NewServeMux()
	handler.registerGatewayMemoryMoveRoutes(mux)
	host := httptest.NewServer(mux)
	defer host.Close()
	content, memoryType := "move over route", "user"
	created, err := memory.Push(ctx, store, "alpha", memory.PushSource{}, []memory.PushItem{{Content: &content, MemoryType: &memoryType}})
	if err != nil || len(created.Results) != 1 || created.Results[0].GatewayMemoryID == nil || created.Results[0].ServerRevision == nil {
		t.Fatalf("create: %+v %v", created, err)
	}
	id, revision := *created.Results[0].GatewayMemoryID, *created.Results[0].ServerRevision
	body, _ := json.Marshal(map[string]any{"target_project": "beta", "base_gateway_revision": revision})
	response, err := http.Post(host.URL+"/v1/projects/alpha/memories/"+id+"/move", "application/json", strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	var moved memory.MoveResponse
	if response.StatusCode != http.StatusOK || json.NewDecoder(response.Body).Decode(&moved) != nil {
		response.Body.Close()
		t.Fatalf("move status=%d", response.StatusCode)
	}
	response.Body.Close()
	if moved.Action != "moved" || moved.GatewayMemoryID != id || moved.SourceProject != "alpha" || moved.ProjectIdent != "beta" {
		t.Fatalf("move response: %+v", moved)
	}
	if _, found := readMovedGatewayMemory(t, store, "alpha", id); found {
		t.Fatal("source membership still contains moved record")
	}
	if current, found := readMovedGatewayMemory(t, store, "beta", id); !found || current.ID != id || current.ProjectIdent != "beta" {
		t.Fatalf("target membership: %+v found=%v", current, found)
	}
	// A same-source stale revision is rejected before any destination write.
	otherContent := "stale move conflict"
	other, err := memory.Push(ctx, store, "alpha", memory.PushSource{}, []memory.PushItem{{Content: &otherContent, MemoryType: &memoryType}})
	if err != nil || other.Results[0].GatewayMemoryID == nil || other.Results[0].ServerRevision == nil {
		t.Fatalf("create conflict record: %+v %v", other, err)
	}
	oldRevision := *other.Results[0].ServerRevision
	updatedContent := "edited conflict record"
	if _, err := memory.Push(ctx, store, "alpha", memory.PushSource{}, []memory.PushItem{{GatewayMemoryID: other.Results[0].GatewayMemoryID, BaseRevision: &oldRevision, Content: &updatedContent}}); err != nil {
		t.Fatal(err)
	}
	staleBody, _ := json.Marshal(map[string]any{"target_project": "beta", "base_gateway_revision": oldRevision})
	conflict, err := http.Post(host.URL+"/v1/projects/alpha/memories/"+*other.Results[0].GatewayMemoryID+"/move", "application/json", strings.NewReader(string(staleBody)))
	if err != nil {
		t.Fatal(err)
	}
	conflict.Body.Close()
	if conflict.StatusCode != http.StatusConflict {
		t.Fatalf("stale move status=%d, want 409", conflict.StatusCode)
	}
	if _, found := readMovedGatewayMemory(t, store, "beta", *other.Results[0].GatewayMemoryID); found {
		t.Fatal("conflicted move created target membership")
	}
	missing, err := http.Post(host.URL+"/v1/projects/alpha/memories/"+id+"/move", "application/json", strings.NewReader(`{"target_project":"missing","base_gateway_revision":1}`))
	if err != nil {
		t.Fatal(err)
	}
	missing.Body.Close()
	if missing.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown destination status=%d, want 404", missing.StatusCode)
	}
	invalidScope, err := http.Post(host.URL+"/v1/projects/alpha/memories/"+id+"/move", "application/json", strings.NewReader(`{"target_project":"Beta","base_gateway_revision":1}`))
	if err != nil {
		t.Fatal(err)
	}
	invalidScope.Body.Close()
	if invalidScope.StatusCode != http.StatusBadRequest {
		t.Fatalf("noncanonical destination status=%d, want 400", invalidScope.StatusCode)
	}
	globalContent, globalType := "global-only preference", "preference"
	global, err := memory.Push(ctx, store, memory.GlobalScopeIdent, memory.PushSource{}, []memory.PushItem{{Content: &globalContent, MemoryType: &globalType}})
	if err != nil || len(global.Results) != 1 || global.Results[0].GatewayMemoryID == nil || global.Results[0].ServerRevision == nil {
		t.Fatalf("create global-only record: %+v %v", global, err)
	}
	reservedBody, _ := json.Marshal(map[string]any{"target_project": "alpha", "base_gateway_revision": *global.Results[0].ServerRevision})
	reserved, err := http.Post(host.URL+"/v1/projects/"+memory.GlobalScopeIdent+"/memories/"+*global.Results[0].GatewayMemoryID+"/move", "application/json", strings.NewReader(string(reservedBody)))
	if err != nil {
		t.Fatal(err)
	}
	reserved.Body.Close()
	if reserved.StatusCode != http.StatusBadRequest {
		t.Fatalf("reserved global type move status=%d, want 400", reserved.StatusCode)
	}
}

func readMovedGatewayMemory(t *testing.T, store *storage.Store, project, id string) (storage.GatewayMemory, bool) {
	t.Helper()
	var record storage.GatewayMemory
	var found bool
	if err := store.WithGatewayMemoryTx(t.Context(), func(tx *storage.GatewayMemoryTx) error {
		var err error
		record, found, err = tx.Memory(t.Context(), project, id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return record, found
}

func TestGatewayMemoryMoveScopeAuthenticationAndValidation(t *testing.T) {
	ctx := t.Context()
	store, err := openGatewayFixture(ctx, filepath.Join(t.TempDir(), "move.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for _, project := range []string{"alpha", "beta"} {
		if err := store.InsertProject(ctx, storage.Project{Ident: project, ChannelName: project, Kind: "adhoc"}); err != nil {
			t.Fatal(err)
		}
	}
	body, typ := "scope record", "user"
	created, err := memory.Push(ctx, store, "alpha", memory.PushSource{}, []memory.PushItem{{Content: &body, MemoryType: &typ}})
	if err != nil {
		t.Fatal(err)
	}
	handler, err := NewHandler(store, "scope-key")
	if err != nil {
		t.Fatal(err)
	}
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	server := httptest.NewServer(handler)
	defer server.Close()
	post := func(token, body string) int {
		t.Helper()
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/v1/projects/alpha/memories/move", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if token != "" {
			request.Header.Set("Authorization", "Bearer "+token)
		}
		request.Header.Set("Content-Type", "application/json")
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		return response.StatusCode
	}
	cases := []struct {
		name, token, body string
		status            int
	}{
		{"unauthenticated", "", `{"target_project":"beta","base_scope_revision":1}`, http.StatusUnauthorized},
		{"missing clock", "scope-key", `{"target_project":"beta"}`, http.StatusBadRequest},
		{"unknown field", "scope-key", `{"target_project":"beta","base_scope_revision":1,"extra":1}`, http.StatusBadRequest},
		{"trailing input", "scope-key", `{"target_project":"beta","base_scope_revision":1} {}`, http.StatusBadRequest},
		{"missing destination", "scope-key", `{"target_project":"missing","base_scope_revision":1}`, http.StatusNotFound},
		{"stale clock", "scope-key", `{"target_project":"beta","base_scope_revision":99,"apply":true}`, http.StatusConflict},
		{"preview", "scope-key", fmt.Sprintf(`{"target_project":"beta","base_scope_revision":%d}`, created.ServerRevision), http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := post(tc.token, tc.body); got != tc.status {
				t.Fatalf("status=%d want=%d", got, tc.status)
			}
		})
	}
	if _, found := readMovedGatewayMemory(t, store, "alpha", *created.Results[0].GatewayMemoryID); !found {
		t.Fatal("validation or preview changed source")
	}
}
