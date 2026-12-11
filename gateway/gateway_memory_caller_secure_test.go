package gateway

import (
	"net/http"
	"testing"

	"github.com/nitecon/amux/storage"
)

// Memory reads through the enrolled stack are served for a device with or
// without a bound agent. The one refusal is the existing instance rule: an
// instance bound to one enrolled node cannot be presented by another.
func TestEnrolledMemoryReadsKeepTheirAuthorization(t *testing.T) {
	store, _, _, _, _, srv, firstClient, secondClient := secureFixture(t, false)
	if err := store.InsertProject(t.Context(), storage.Project{Ident: "alpha", ChannelName: "internal", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	actor := apiActor()
	read := func(client *http.Client, path string, bound bool) int {
		t.Helper()
		request, err := http.NewRequest(http.MethodGet, srv.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if bound {
			request.Header.Set("X-Agent-Session-Id", actor.SessionID)
			request.Header.Set("X-Agent-Instance-Id", actor.InstanceID)
			request.Header.Set("X-Agent-Provider", actor.Provider)
			request.Header.Set("X-Agent-OS", actor.OS)
		}
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		return response.StatusCode
	}
	for _, path := range []string{"/v1/projects/alpha/memories", "/v1/memories/projects"} {
		for _, check := range []struct {
			name   string
			client *http.Client
			bound  bool
			want   int
		}{
			{"device only", firstClient, false, http.StatusOK},
			{"bound agent, unregistered session", firstClient, true, http.StatusOK},
			{"bound agent again", firstClient, true, http.StatusOK},
			{"other device", secondClient, false, http.StatusOK},
			{"other device presenting the first device's instance", secondClient, true, http.StatusForbidden},
		} {
			if got := read(check.client, path, check.bound); got != check.want {
				t.Fatalf("%s %s: status %d, want %d", path, check.name, got, check.want)
			}
		}
	}
}
