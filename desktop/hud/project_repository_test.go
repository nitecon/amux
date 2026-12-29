package hud

import (
	"context"
	"net/http"
	"strings"
	"testing"

	fynetest "fyne.io/fyne/v2/test"
	projectid "github.com/nitecon/amux/identity/project"
)

func TestWorkspaceRepositoryMappingEnablesCheckout(t *testing.T) {
	fixture := startEditorBrowser(t, func(handler http.Handler) http.Handler { return handler })
	b := fixture.browser
	project := b.selectedProject
	openBrowserSettingsPage(t, b, "Workspace")
	if b.repositorySelection != project || project == "" || b.repositorySave.Disabled() {
		t.Fatalf("mapping unavailable for selected project %q", project)
	}
	for _, tt := range []struct {
		name, remote, canonical string
	}{
		{"bind missing repository", "git@github.com:example/inara.git", "github.com/example/inara"},
		{"change repository", "https://gitlab.com/group/inara.git", "gitlab.com/group/inara"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b.repositoryEntry.SetText(tt.remote)
			fynetest.Tap(b.repositorySave)
			waitBrowser(t, fixture.callbacks, func() bool {
				return strings.Contains(b.repositoryStatus.Text, "Repository mapping saved.")
			})
			mapped, err := fixture.store.Project(context.Background(), project)
			if err != nil || mapped == nil || mapped.CanonicalRemote == nil || *mapped.CanonicalRemote != tt.canonical {
				t.Fatalf("mapping: %+v, %v", mapped, err)
			}
			if err := projectid.ValidateBinding(mapped.Kind, mapped.CanonicalRemote, projectid.Identity{Upstream: tt.canonical}); err != nil {
				t.Fatalf("mapped checkout rejected: %v", err)
			}
			if err := projectid.ValidateBinding(mapped.Kind, mapped.CanonicalRemote, projectid.Identity{Upstream: "github.com/other/repo"}); err == nil {
				t.Fatal("mapping accepted an unrelated checkout")
			}
		})
	}
	b.repositoryEntry.SetText("not a repository")
	fynetest.Tap(b.repositorySave)
	if !strings.Contains(b.repositoryStatus.Text, "valid Git repository URL") {
		t.Fatalf("invalid URL accepted: %q", b.repositoryStatus.Text)
	}
	b.selectProject("")
	if !b.repositorySave.Disabled() || !b.repositoryEntry.Disabled() {
		t.Fatal("repository mapping enabled without a gateway project")
	}
}
