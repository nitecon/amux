package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nitecon/amux/storage"
)

func TestProjectDeleteRequiresConfirmationAndSuppressesAutomaticRecreation(t *testing.T) {
	ctx := context.Background()
	store, err := openGatewayFixture(ctx, filepath.Join(t.TempDir(), "application.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.InsertProject(ctx, storage.Project{Ident: "demo", ChannelName: "internal", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	handler, err := NewHandler(store, "fixture-key")
	if err != nil {
		t.Fatal(err)
	}
	for _, attempt := range []struct {
		method, path, body, token string
		want                      int
	}{
		{http.MethodDelete, "/v1/projects/demo", `{"confirmation":"demo"}`, "", 401},
		{http.MethodDelete, "/v1/projects/demo", `{"confirmation":"DEMO"}`, "fixture-key", 400},
		{http.MethodDelete, "/v1/projects/demo", `{"confirmation":"demo"}`, "fixture-key", 204},
		{http.MethodPost, "/v1/projects", `{"ident":"demo","repo_url":"github.com/example/demo"}`, "fixture-key", 410},
		{http.MethodPost, "/v1/projects", `{"ident":"demo","repo_url":"github.com/example/demo","recreate":true}`, "fixture-key", 200},
	} {
		request := httptest.NewRequest(attempt.method, attempt.path, strings.NewReader(attempt.body))
		if attempt.token != "" {
			request.Header.Set("Authorization", "Bearer "+attempt.token)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != attempt.want {
			t.Fatalf("%s %s returned %d, expected %d: %s", attempt.method, attempt.path, response.Code, attempt.want, response.Body.String())
		}
	}
}

func TestExternalAdhocRegistrationHealsRepositoryWithoutChannelPlugin(t *testing.T) {
	_, handler := taskAPI(t)
	register := func(body string) projectRegistration {
		t.Helper()
		response := taskRequest(handler, http.MethodPost, "/v1/projects", body, nil)
		var result projectRegistration
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &result) != nil {
			t.Fatalf("registration: %d %s", response.Code, response.Body.String())
		}
		return result
	}
	// The source fixture defaults to an unconfigured external channel. The Go
	// server defaults to internal, so select that external channel explicitly.
	adhoc := register(`{"ident":"/home/someone/tmp","channel":"missing-provider"}`)
	if adhoc.Ident != "tmp" || adhoc.Channel != "missing-provider" || adhoc.Kind != "adhoc" || adhoc.Room != "" || adhoc.RepoFullName != nil {
		t.Fatalf("adhoc registration did not stay lazy: %+v", adhoc)
	}
	healed := register(`{"ident":"tmp","repo_url":"git@github.com:nitecon/tmp.git"}`)
	if healed.Ident != "tmp" || healed.Channel != "missing-provider" || healed.Kind != "repo" || healed.Room != "" || healed.RepoFullName == nil || *healed.RepoFullName != "nitecon/tmp" {
		t.Fatalf("repository healing changed room or required a plugin: %+v", healed)
	}
}

func TestRepositoryURLMapping(t *testing.T) {
	store, handler := taskAPI(t)
	ctx := context.Background()
	for _, ident := range []string{"inara", "other"} {
		if err := store.InsertProject(ctx, storage.Project{Ident: ident, ChannelName: "internal", RoomID: ident, Kind: "repo"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, tt := range []struct {
		name, ident, body, wantRemote string
		status                        int
	}{
		{"bind legacy project", "inara", `{"repo_url":"git@github.com:Example/Inara.git"}`, "github.com/example/inara", 200},
		{"invalid URL preserves binding", "inara", `{"repo_url":"/tmp/repo"}`, "github.com/example/inara", 400},
		{"empty URL preserves binding", "inara", `{"repo_url":""}`, "github.com/example/inara", 400},
		{"duplicate rejected", "other", `{"repo_url":"https://github.com/example/inara.git"}`, "", 409},
		{"replace mapping", "inara", `{"repo_url":"https://gitlab.com/group/inara.git"}`, "gitlab.com/group/inara", 200},
		{"missing project", "missing", `{"repo_url":"https://github.com/example/missing.git"}`, "", 404},
	} {
		t.Run(tt.name, func(t *testing.T) {
			response := taskRequest(handler, http.MethodPatch, "/v1/projects/"+tt.ident+"/repo", tt.body, nil)
			if response.Code != tt.status {
				t.Fatalf("Recv: %d %s\n Want: %d", response.Code, response.Body.String(), tt.status)
			}
			mapped, err := store.Project(ctx, tt.ident)
			if err != nil {
				t.Fatal(err)
			}
			if tt.wantRemote != "" {
				if mapped == nil || mapped.CanonicalRemote == nil || *mapped.CanonicalRemote != tt.wantRemote || mapped.Kind != "repo" || mapped.RoomID != tt.ident {
					t.Fatalf("incorrect stored mapping: %+v", mapped)
				}
			} else if mapped != nil && mapped.CanonicalRemote != nil {
				t.Fatalf("failed request saved a mapping: %+v", mapped)
			}
		})
	}
}
