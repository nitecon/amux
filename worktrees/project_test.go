package worktrees

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/nitecon/amux/config"
)

func TestResolveProjectOrder(t *testing.T) {
	requireGitIntegration(t)
	ctx := t.Context()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_GATEWAY_PROJECT", "")
	t.Setenv("AMUX_SETTINGS_KEY", "fixture")
	git := func(directory string, args ...string) {
		t.Helper()
		command := exec.Command("git", args...)
		command.Dir = directory
		command.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, output)
		}
	}
	// The checkout directory name deliberately differs from the project ID.
	checkout := filepath.Join(home, "src", "renamed")
	nested := filepath.Join(checkout, "pkg")
	unrelated := filepath.Join(home, "elsewhere")
	for _, directory := range []string{nested, unrelated} {
		if err := os.MkdirAll(directory, 0700); err != nil {
			t.Fatal(err)
		}
	}
	git(checkout, "init", "-q")
	git(checkout, "commit", "-q", "--allow-empty", "-m", "init")
	root, err := WorktreeRoot("", "")
	if err != nil {
		t.Fatal(err)
	}
	const task = "11111111-1111-4111-8111-111111111111"
	managed, err := TaskWorktreePath(root, "demo", task)
	if err != nil {
		t.Fatal(err)
	}
	unmarked, err := TaskWorktreePath(root, "demo", "22222222-2222-4222-8222-222222222222")
	if err != nil {
		t.Fatal(err)
	}
	git(checkout, "worktree", "add", "-q", "-b", "task", managed)
	git(checkout, "worktree", "add", "-q", "-b", "other", unmarked)
	if err := markManagedWorktree(ctx, managed); err != nil {
		t.Fatal(err)
	}
	if err := config.SaveClient(filepath.Join(home, ".amux", "config.yaml"), config.Client{
		GatewayEndpoint: "http://127.0.0.1:1", APIKeyEnv: "AMUX_SETTINGS_KEY", Projects: map[string]string{"demo": checkout},
	}); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, directory, explicit, bound, want string
	}{
		{"registered checkout", checkout, "", "", "demo"},
		{"inside registered checkout", nested, "", "", "demo"},
		{"managed task worktree", managed, "", "", "demo"},
		{"bound worker beats checkout", checkout, "", "Bound", "bound"},
		{"explicit beats bound worker", checkout, " Other ", "bound", "other"},
		{"unmarked worktree", unmarked, "", "", ""},
		{"unrelated directory", unrelated, "", "", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Chdir(test.directory)
			t.Setenv("AMUX_GATEWAY_PROJECT", test.bound)
			project, err := ResolveProject(ctx, test.explicit)
			if project != test.want || (test.want == "") != errors.Is(err, ErrNoProject) {
				t.Fatalf("project=%q err=%v", project, err)
			}
		})
	}
}
