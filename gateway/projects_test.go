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
