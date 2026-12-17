package client

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/nitecon/amux/config"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
)

func TestConfiguredBindingsMatchFirstCheckoutAndRegisterOnlyExplicitProjects(t *testing.T) {
	root := t.TempDir()
	remote := "https://github.com/nitecon/sample"
	first := filepath.Join(root, "sample")
	newRemote := "https://github.com/nitecon/new-repo"
	newCheckout := filepath.Join(root, "new-repo")
	sampleRepo, newRepo := "github.com/nitecon/sample", "github.com/nitecon/new-repo"
	second, wrong := t.TempDir(), t.TempDir()
	discover := func(_ context.Context, parent string) []projectid.LocalCheckout {
		if parent != root {
			t.Fatalf("discover root = %q, want %q", parent, root)
		}
		return []projectid.LocalCheckout{
			{Directory: newCheckout, CanonicalRemote: &newRepo},
			{Directory: first, CanonicalRemote: &sampleRepo},
			{Directory: filepath.Join(root, "sample.bak"), CanonicalRemote: &sampleRepo},
			{Directory: filepath.Join(root, "sample_gorebuild"), CanonicalRemote: &sampleRepo},
		}
	}
	resolve := func(_ context.Context, directory string) (projectid.Identity, error) {
		switch directory {
		case second:
			return projectid.Identity{Directory: directory, Upstream: sampleRepo}, nil
		case wrong:
			return projectid.Identity{Directory: directory, Upstream: "github.com/nitecon/wrong"}, nil
		default:
			return projectid.Identity{}, fmt.Errorf("unexpected checkout %q", directory)
		}
	}
	var registered atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/projects" {
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodPost {
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["ident"] != "new-repo" || body["repo_url"] != "github.com/nitecon/new-repo" {
				http.Error(w, "unexpected registration", http.StatusBadRequest)
				return
			}
			registered.Store(true)
			return
		}
		inventory := []storage.ProjectOverview{{Project: storage.Project{Ident: "sample", CanonicalRemote: &remote}}}
		if registered.Load() {
			inventory = append(inventory, storage.ProjectOverview{Project: storage.Project{Ident: "new-repo", CanonicalRemote: &newRemote}})
		}
		_ = json.NewEncoder(w).Encode(inventory)
	}))
	defer server.Close()
	client, err := gatewayclient.New(server.URL, "test-key", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name         string
		urls         []string
		explicit     map[string]string
		want         map[string]string
		wantRegister bool
		wantError    bool
	}{
		{name: "discovery selects first matching checkout", want: map[string]string{"sample": first}},
		{name: "existing URL resolves the discovered checkout", urls: []string{remote + ".git"}, want: map[string]string{"sample": first}},
		{name: "explicit checkout overrides discovery", urls: []string{remote + ".git"}, explicit: map[string]string{"sample": second}, want: map[string]string{"sample": second}},
		{name: "explicit checkout for another repository is rejected", explicit: map[string]string{"sample": wrong}, wantError: true},
		{name: "explicit URL registers new project", urls: []string{newRemote}, want: map[string]string{"sample": first, "new-repo": newCheckout}, wantRegister: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			registered.Store(false)
			settings := config.Client{ProjectsDirectory: root, Projects: tt.explicit, ProjectURLs: tt.urls}
			bindings, err := resolveBindings(t.Context(), client, settings, "", discover, resolve)
			if !maps.Equal(bindings, tt.want) || (err != nil) != tt.wantError || registered.Load() != tt.wantRegister {
				t.Errorf("resolveBindings\n Recv: bindings=%v, error=%v, registered=%t\n Want: bindings=%v, error=%t, registered=%t",
					bindings, err, registered.Load(), tt.want, tt.wantError, tt.wantRegister)
			}
		})
	}
}
