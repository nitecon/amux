package hud

import (
	"context"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	fynetest "fyne.io/fyne/v2/test"
)

func TestAddProjectButtonOpensWizard(t *testing.T) {
	b := newLocalBrowser(t)
	fynetest.Tap(b.addProjectButton)
	if b.mainView != "Checkout" {
		t.Fatalf("add project view\n Recv: %#v\n Want %#v", b.mainView, "Checkout")
	}
	for _, label := range []string{"Add Existing Checkout", cloneInProjects, cloneAtLocation} {
		if findSettingsButton(b.checkoutPage, label) == nil {
			t.Errorf("add project wizard is missing %q", label)
		}
	}
	if button := findSettingsButton(b.checkoutPage, cloneInProjects); button != nil && !button.Disabled() {
		t.Error("clone in projects directory should wait for a projects directory")
	}
}

func TestAddProjectClonesAndRegistersWithGateway(t *testing.T) {
	if os.Getenv("AMUX_INTEGRATION") != "1" {
		t.Skip("set AMUX_INTEGRATION=1 to exercise real Git clones")
	}
	fixture := startEditorBrowser(t, func(handler http.Handler) http.Handler { return handler })
	root := t.TempDir()
	source := filepath.Join(root, "source.git")
	if output, err := exec.Command("git", "init", "--bare", source).CombinedOutput(); err != nil {
		t.Fatalf("prepare Git source: %v: %s", err, output)
	}
	existing := filepath.Join(root, "existing")
	for _, args := range [][]string{
		{"init", existing},
		{"-C", existing, "remote", "add", "origin", "https://github.com/example/widget.git"},
	} {
		if output, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("prepare existing checkout: %v: %s", err, output)
		}
	}
	tests := []struct {
		name, method, destination, repository string
		want, wantErr                         string
	}{
		{name: "existing checkout", method: openInFolder, destination: existing, want: "widget"},
		{name: "clone without a remote origin", method: cloneInProjects, repository: source,
			wantErr: "the checkout needs a Git origin before it can be registered"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			checkout, err := fixture.browser.addProject(context.Background(), tt.method, root, tt.destination, tt.repository)
			if tt.wantErr != "" {
				if err == nil || err.Error() != tt.wantErr {
					t.Fatalf("addProject(%s)\n Recv: %#v\n Want %#v", tt.method, err, tt.wantErr)
				}
				if !localCheckoutAvailable(filepath.Join(root, "source")) {
					t.Fatal("the repository was not cloned under the projects directory")
				}
				return
			}
			if err != nil || checkout.GatewayProject != tt.want {
				t.Fatalf("addProject(%s)\n Recv: %#v, %v\n Want %#v", tt.method, checkout.GatewayProject, err, tt.want)
			}
			project, err := fixture.store.Project(context.Background(), tt.want)
			if err != nil || project == nil {
				t.Fatalf("gateway project %q was not registered: %v", tt.want, err)
			}
		})
	}
}
