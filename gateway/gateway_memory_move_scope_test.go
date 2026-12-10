package gateway

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/storage"
)

func TestGatewayMemoryMoveScopeAuthenticationAndValidation(t *testing.T) {
	ctx := t.Context()
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "move.db"))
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
