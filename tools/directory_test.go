package tools

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestDirectoryViews(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "file"), []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".hidden"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	got, err := List(context.Background(), dir, ".", true, false)
	if err != nil || got != "sub/\nfile  5B\n" {
		t.Fatalf("list=%q, err=%v", got, err)
	}
	got, err = Tree(context.Background(), dir, ".", 1, 1)
	want := filepath.Base(dir) + "/\n  sub/\n  [+1 more]\n"
	if err != nil || got != want {
		t.Fatalf("tree=%q, want=%q err=%v", got, want, err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "sub", "deep"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sub", "deep", "item"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	var paths []string
	err = walkCheckout(context.Background(), dir, -1, func(path string, _ os.DirEntry) { paths = append(paths, filepath.ToSlash(path)) })
	if err != nil || !strings.Contains(strings.Join(paths, ","), "sub/deep/item") {
		t.Fatalf("unbounded walk=%v err=%v", paths, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := List(ctx, dir, ".", false, false); err != context.Canceled {
		t.Fatalf("cancel=%v", err)
	}
}

func TestReferenceDirectoryParity(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	env := referenceAgentToolsEnv(t)
	version := exec.Command(binary, "--version")
	version.Env = env
	output, err := version.Output()
	if err != nil || strings.TrimSpace(string(output)) != "agent-tools 2.0.0" {
		t.Fatalf("version: %q %v", output, err)
	}
	write := func(path, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, path)), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, path), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("project/.gitignore", "*.log\n!keep.log\nnested/hidden.txt\n")
	write("project/.ignore", "!keep.log\n!/.shown\n")
	write("project/.shown", "visible by negation")
	write("project/.hidden", "hidden")
	write("project/drop.log", "ignored")
	write("project/keep.log", "included")
	write("project/nested/.gitignore", "*.tmp\n")
	write("project/nested/hidden.txt", "ignored")
	write("project/nested/drop.tmp", "ignored")
	write("project/nested/show.txt", "visible")
	write("project/nested/deep/data", "nested")
	write("project/nested/.ignore", "!show.tmp\n")
	write("project/nested/show.tmp", "included")
	write("project/sibling/show.tmp", "unaffected by nested rules")
	write("project/sibling/hidden.txt", "unaffected by nested rules")
	write("standalone/.gitignore", "*.tmp\n")
	write("standalone/.ignore", "*.log\n")
	write("standalone/show.tmp", "not a git repo")
	write("standalone/drop.log", "ignored")
	write(".ignore", "parent-ignored\n")
	write("standalone/parent-ignored", "ignored by parent")
	write("project/large", strings.Repeat("x", 1536))
	write("project/.git/info/exclude", "excluded.txt\n")
	write("project/excluded.txt", "ignored")
	_ = os.Symlink("nested", filepath.Join(dir, "project", "linkdir"))
	_ = os.Symlink("missing", filepath.Join(dir, "project", "dangling"))
	_ = os.Symlink("project", filepath.Join(dir, "project-link"))
	compare := func(t *testing.T, args []string, got string, gotErr error) {
		t.Helper()
		cmd := exec.Command(binary, args...)
		cmd.Dir = dir
		cmd.Env = env
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		refErr := cmd.Run()
		want := stdout.String()
		if refErr != nil {
			want += stderr.String()
		}
		if (gotErr != nil) != (refErr != nil) {
			t.Fatalf("error mismatch native=%v ref=%v output=%q", gotErr, refErr, want)
		}
		if gotErr != nil {
			got = gotErr.Error()
		}
		if got != want {
			t.Fatalf("native=%q\nreference=%q", got, want)
		}
	}
	ctx := context.Background()
	for _, tc := range []struct {
		name       string
		depth, max int
	}{{"normal", 3, 20}, {"zero-depth", 0, 20}, {"shallow", 1, 20}, {"truncate", 3, 2}, {"zero-max", 3, 0}} {
		t.Run("tree/"+tc.name, func(t *testing.T) {
			got, err := Tree(ctx, dir, "project", tc.depth, tc.max)
			compare(t, []string{"tree", "project", "--depth", strconv.Itoa(tc.depth), "--max-files", strconv.Itoa(tc.max)}, got, err)
		})
	}
	for _, tc := range []struct {
		name       string
		sizes, all bool
	}{{"default", false, false}, {"sizes", true, false}, {"all", false, true}, {"all-sizes", true, true}} {
		t.Run("list/"+tc.name, func(t *testing.T) {
			args := []string{"list", "project"}
			if tc.sizes {
				args = append(args, "--sizes")
			}
			if tc.all {
				args = append(args, "--all")
			}
			got, err := List(ctx, dir, "project", tc.sizes, tc.all)
			compare(t, args, got, err)
		})
	}
	t.Run("missing-tree", func(t *testing.T) {
		got, err := Tree(ctx, dir, "missing", 3, 20)
		compare(t, []string{"tree", "missing"}, got, err)
	})
	t.Run("missing-list", func(t *testing.T) {
		got, err := List(ctx, dir, "missing", false, false)
		compare(t, []string{"list", "missing"}, got, err)
	})
	t.Run("standalone", func(t *testing.T) {
		got, err := Tree(ctx, dir, "standalone", 3, 20)
		compare(t, []string{"tree", "standalone"}, got, err)
	})
	t.Run("subdirectory", func(t *testing.T) {
		got, err := Tree(ctx, dir, "project/nested", 3, 20)
		compare(t, []string{"tree", "project/nested"}, got, err)
	})
	if _, err := os.Lstat(filepath.Join(dir, "project-link")); err == nil {
		t.Run("root-symlink", func(t *testing.T) {
			got, err := Tree(ctx, dir, "project-link", 3, 20)
			compare(t, []string{"tree", "project-link"}, got, err)
		})
	}
	t.Run("worktree", func(t *testing.T) {
		if _, err := exec.LookPath("git"); err != nil {
			t.Skip("git unavailable")
		}
		run := func(args ...string) {
			t.Helper()
			cmd := exec.Command("git", args...)
			cmd.Dir = dir
			cmd.Env = env
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git %v: %s: %v", args, out, err)
			}
		}
		run("init", "-q", "repo")
		write("repo/visible", "visible")
		run("-C", "repo", "add", "visible")
		run("-C", "repo", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "fixture")
		run("-C", "repo", "worktree", "add", "--detach", "../worktree")
		write("repo/.git/info/exclude", "ignored-worktree\n")
		write("worktree/ignored-worktree", "ignored")
		got, err := Tree(ctx, dir, "worktree", 3, 20)
		compare(t, []string{"tree", "worktree"}, got, err)
	})
}

func TestExplicitIgnoredRootStillAppliesDescendantRules(t *testing.T) {
	dir := t.TempDir()
	writeFixture(t, dir, ".gitignore", "ignored */\n*.log\n!keep.log\n")
	writeFixture(t, dir, ".ignore", "*.secret\n!permit.secret\n")
	if err := os.MkdirAll(filepath.Join(dir, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join("ignored [tmp]", "deeper")
	writeFixture(t, dir, filepath.Join(root, "visible.go"), "package example\n")
	writeFixture(t, dir, filepath.Join(root, "drop.log"), "ignore")
	writeFixture(t, dir, filepath.Join(root, "keep.log"), "allow")
	writeFixture(t, dir, filepath.Join(root, "drop.secret"), "ignore")
	writeFixture(t, dir, filepath.Join(root, "permit.secret"), "allow")
	writeFixture(t, dir, filepath.Join(root, "sub", ".gitignore"), "*.tmp\n")
	writeFixture(t, dir, filepath.Join(root, "sub", "excluded.tmp"), "ignore")
	writeFixture(t, dir, filepath.Join(root, "sub", "visible.txt"), "allow")
	tree, err := Tree(context.Background(), dir, root, 3, 20)
	if err != nil {
		t.Fatal(err)
	}
	want := "deeper/\n  sub/\n    visible.txt\n  keep.log\n  permit.secret\n  visible.go\n"
	if tree != want {
		t.Fatalf("tree=%q want=%q", tree, want)
	}
	summary, err := Summary(context.Background(), dir, root)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(summary, "Files: 4") {
		t.Fatalf("summary=%q", summary)
	}
	if binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS"); binary != "" {
		binary, err = filepath.Abs(binary)
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct{ command, native string }{{"tree", tree}, {"summary", summary}} {
			t.Run("reference-"+tc.command, func(t *testing.T) {
				cmd := exec.Command(binary, tc.command, root)
				cmd.Dir = dir
				cmd.Env = referenceAgentToolsEnv(t)
				output, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("reference=%q err=%v", output, err)
				}
				ref := strings.TrimPrefix(string(output), "No index found. Building...\n")
				if tc.native != ref {
					t.Fatalf("native=%q\nreference=%q", tc.native, ref)
				}
			})
		}
	}
}

func TestIndexNestedWorktreeWithinIgnoredParent(t *testing.T) {
	repo := t.TempDir()
	worktree := filepath.Join(repo, "ignored", "worktree")
	metadata := filepath.Join(repo, ".git", "worktrees", "nested")
	writeFixture(t, repo, ".git/worktrees/nested/commondir", "../..\n")
	writeFixture(t, worktree, ".git", "gitdir: "+metadata+"\n")
	writeFixture(t, repo, ".gitignore", "ignored/\n*.log\n")
	writeFixture(t, worktree, ".gitignore", "ignored/\n*.log\n")
	writeFixture(t, worktree, "code.go", "package example\nfunc Existing() {}\n")
	ops := CheckoutTools{Git: &checkoutFixtureGit{root: worktree, origin: "https://github.com/example/project.git", revision: strings.Repeat("a", 40)}}
	checkIndexNestedWorktree(t, worktree, ops)
}

func TestIndexNativeNestedWorktreeWithinIgnoredParent(t *testing.T) {
	requireKnowledgeGitIntegration(t)
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git unavailable")
	}
	repo := t.TempDir()
	env := referenceAgentToolsEnv(t, "GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid", "GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid")
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s %v", args, out, err)
		}
	}
	git("init", "-q")
	git("remote", "add", "origin", "https://github.com/example/project.git")
	writeFixture(t, repo, ".gitignore", "ignored/\n*.log\n")
	writeFixture(t, repo, "code.go", "package example\nfunc Existing() {}\n")
	git("add", ".")
	git("commit", "-qm", "initial")
	git("worktree", "add", "--detach", filepath.Join(repo, "ignored", "worktree"))
	worktree := filepath.Join(repo, "ignored", "worktree")
	checkIndexNestedWorktree(t, worktree, CheckoutTools{})
}

func checkIndexNestedWorktree(t *testing.T, worktree string, ops CheckoutTools) {
	t.Helper()
	writeFixture(t, worktree, "added.go", "package example\nfunc Added() {}\n")
	writeFixture(t, worktree, "hidden.log", "ignored")
	index, err := ops.BuildIndex(t.Context(), "project", worktree)
	if err != nil {
		t.Fatal(err)
	}
	paths := map[string]bool{}
	for _, file := range index.Files {
		paths[file.Path] = true
	}
	if !paths["code.go"] || !paths["added.go"] || paths["hidden.log"] {
		t.Fatalf("indexed files=%v", paths)
	}
}
