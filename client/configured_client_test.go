package client

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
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
	makeConfiguredCheckout(t, root, "sample.bak", remote)
	first := makeConfiguredCheckout(t, root, "sample", remote)
	makeConfiguredCheckout(t, root, "sample_gorebuild", remote)
	newRemote := "https://github.com/nitecon/new-repo"
	newCheckout := makeConfiguredCheckout(t, root, "new-repo", newRemote)
	var registered atomic.Bool
	second := makeConfiguredCheckout(t, t.TempDir(), "second", remote)
	wrong := makeConfiguredCheckout(t, t.TempDir(), "wrong", "https://github.com/nitecon/wrong")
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
	settings := config.Client{ProjectsDirectory: root}
	ctx := context.Background()
	bindings, err := configuredBindings(ctx, client, settings)
	if err != nil || len(bindings) != 1 || bindings["sample"] != first {
		t.Fatalf("discovery did not select the first matching checkout only: %v, %v", bindings, err)
	}
	settings.ProjectURLs = []string{remote + ".git"}
	bindings, err = configuredBindings(ctx, client, settings)
	if err != nil || bindings["sample"] != first {
		t.Fatalf("URL did not resolve existing checkout: %v, %v", bindings, err)
	}
	settings.Projects = map[string]string{"sample": second}
	bindings, err = configuredBindings(ctx, client, settings)
	if err != nil || bindings["sample"] != second {
		t.Fatalf("moved %v, %v; expected %s", bindings, err, second)
	}
	settings.Projects["sample"] = wrong
	if _, err := configuredBindings(ctx, client, settings); err == nil {
		t.Fatal("accepted a checkout for a different repository")
	}
	settings.Projects = nil
	settings.ProjectURLs = []string{newRemote}
	bindings, err = configuredBindings(ctx, client, settings)
	if err != nil || len(bindings) != 2 || bindings["new-repo"] != newCheckout {
		t.Fatalf("explicit registration did not bind its checkout: %v, %v", bindings, err)
	}
}

func makeConfiguredCheckout(t *testing.T, root, name, remote string) string {
	t.Helper()
	dir := filepath.Join(root, name)
	for _, args := range [][]string{{"init", "--quiet", dir}, {"-C", dir, "remote", "add", "origin", remote}} {
		if output, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, output)
		}
	}
	checkout, err := projectid.ResolveCheckout(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	return checkout.Directory
}
