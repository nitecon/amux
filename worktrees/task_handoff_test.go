package worktrees

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPublishedTaskCommitAgainstRealGit(t *testing.T) {
	requireGitIntegration(t)
	directory, origin := t.TempDir(), t.TempDir()
	const repository = "github.com/example/portable"
	const branch = "amux/task"
	fixtureGit(t, origin, "init", "--bare", "--initial-branch=main")
	fixtureGit(t, directory, "init", "--initial-branch="+branch)
	fixtureGit(t, directory, "config", "url."+filepath.ToSlash(origin)+".insteadOf", "https://"+repository)
	fixtureGit(t, directory, "remote", "add", "origin", "https://"+repository)
	fixtureGit(t, directory, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-m", "published")
	fixtureGit(t, directory, "push", "origin", branch)
	w := New(directory)
	published, err := w.gitValue(t.Context(), directory, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name, wantError string
		setup           func(*testing.T)
	}{
		{name: "clean published"},
		{name: "dirty checkout", wantError: "pending changes", setup: func(t *testing.T) {
			dirty := filepath.Join(directory, "untracked")
			if err := os.WriteFile(dirty, []byte("keep"), 0600); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				data, err := os.ReadFile(dirty)
				if err != nil || string(data) != "keep" {
					t.Errorf("dirty file changed: %q, %v", data, err)
				}
				if err := os.Remove(dirty); err != nil {
					t.Error(err)
				}
			})
		}},
		{name: "unpublished commit", wantError: "push the current commit", setup: func(t *testing.T) {
			fixtureGit(t, directory, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-m", "not published")
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.setup != nil {
				tt.setup(t)
			}
			got, err := w.PublishedTaskCommit(t.Context(), repository, "origin", branch)
			if tt.wantError == "" {
				if err != nil || got != published {
					t.Errorf("PublishedTaskCommit\n Recv: %q, %v\n Want: %q, nil", got, err, published)
				}
			} else if got != "" || err == nil || !strings.Contains(err.Error(), tt.wantError) {
				t.Errorf("PublishedTaskCommit\n Recv: %q, %v\n Want: empty commit and error containing %q", got, err, tt.wantError)
			}
		})
	}
}
