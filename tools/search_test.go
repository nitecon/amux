package tools

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nitecon/amux/storage"
)

type searchIndexGateway struct {
	indexes map[string]storage.CodeIndex
	alter   bool
}

func (*searchIndexGateway) Projects(context.Context) ([]storage.ProjectOverview, error) {
	return []storage.ProjectOverview{{Project: storage.Project{Ident: "project", Kind: "repo"}}}, nil
}

func (g *searchIndexGateway) SaveCodeIndex(_ context.Context, index storage.CodeIndex) error {
	g.indexes[index.ProjectIdent+"/"+index.CheckoutID] = index
	return nil
}
func (g *searchIndexGateway) CodeIndex(_ context.Context, project, checkout string) (*storage.CodeIndex, error) {
	index, ok := g.indexes[project+"/"+checkout]
	if !ok {
		return nil, nil
	}
	if g.alter {
		index.ContentFingerprint = "stale"
	}
	return &index, nil
}

func searchGit(t *testing.T, root string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.test", "GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.test", "GIT_CONFIG_NOSYSTEM=1")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, output)
	}
}
func searchFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	searchGit(t, root, "init", "--initial-branch=main")
	searchGit(t, root, "remote", "add", "origin", "git@github.com:example/search.git")
	writeSearchFixture(t, root)
	searchGit(t, root, "add", ".")
	searchGit(t, root, "commit", "-m", "fixture")
	return root
}

func writeSearchFixture(t *testing.T, root string) {
	t.Helper()
	files := map[string]string{
		"code.go":   "package fixture\nfunc Find() {}\nfunc Finding() {}\nfunc AlphaFind() {}\nfunc find() {}\n",
		"notes.txt": "notes\n",
	}
	for path, contents := range files {
		writeFixture(t, root, path, contents)
	}
}

func TestSQLiteLike(t *testing.T) {
	for _, tt := range []struct {
		value, pattern string
		want           bool
	}{
		{"Foobar", "%FOO%", true}, {"FOO", "f_o", true}, {"Ä", "ä", false}, {"a世", "a_", true}, {"a", "a_", false}, {"anything", "%%", true}, {"before\x00after", "%after%", false},
	} {
		if got := sqliteLike(tt.value, tt.pattern); got != tt.want {
			t.Errorf("LIKE(%q,%q) = %v", tt.value, tt.pattern, got)
		}
	}
}

func TestSearchAndLookupFollowCurrentCheckout(t *testing.T) {
	ctx := context.Background()
	root, worktree := t.TempDir(), t.TempDir()
	writeSearchFixture(t, root)
	mainOps := CheckoutTools{Git: &checkoutFixtureGit{root: root, origin: "https://github.com/example/search", revision: strings.Repeat("a", 40)}}
	taskOps := CheckoutTools{Git: &checkoutFixtureGit{root: worktree, origin: "https://github.com/example/search", revision: strings.Repeat("b", 40)}}
	if err := os.WriteFile(filepath.Join(worktree, "code.go"), []byte("package fixture\n\nfunc TaskOnly() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gateway := &searchIndexGateway{indexes: map[string]storage.CodeIndex{}}
	options := SearchOptions{Type: "symbol", Limit: 20}
	mainResult, err := mainOps.Search(ctx, gateway, "project", root, "Find", options)
	if err != nil || !strings.Contains(mainResult, "AlphaFind") || !strings.Contains(mainResult, "Finding") {
		t.Fatalf("main search = %q %v", mainResult, err)
	}
	taskResult, err := taskOps.Search(ctx, gateway, "project", worktree, "TaskOnly", options)
	if err != nil || !strings.Contains(taskResult, "code.go:3-3") {
		t.Fatalf("task search = %q %v", taskResult, err)
	}
	if result, err := mainOps.Search(ctx, gateway, "project", root, "TaskOnly", options); err != nil || result != "" {
		t.Fatalf("cross-worktree result = %q %v", result, err)
	}
	if err := os.WriteFile(filepath.Join(root, "code.go"), []byte("package fixture\n\nfunc Edited() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	result, err := mainOps.Search(ctx, gateway, "project", root, "Edited", options)
	if err != nil || !strings.Contains(result, "code.go:3-3") {
		t.Fatalf("edited result = %q %v", result, err)
	}
	source, err := mainOps.SymbolLookup(ctx, gateway, "project", root, "Edited", "")
	if err != nil || !strings.Contains(source, "3 | func Edited()") {
		t.Fatalf("lookup = %q %v", source, err)
	}
	nested := filepath.Join(root, "nested")
	if err := os.Mkdir(nested, 0700); err != nil {
		t.Fatal(err)
	}
	if source, err := mainOps.SymbolLookup(ctx, gateway, "project", nested, "Edited", ""); err != nil || !strings.Contains(source, "3 | func Edited()") {
		t.Fatalf("lookup from nested checkout directory = %q %v", source, err)
	}
	if _, err := Search(ctx, nil, "", "", "x", SearchOptions{Type: "invalid", Limit: 20}); err == nil || !strings.Contains(err.Error(), "search type") {
		t.Fatalf("unsupported search type validation: %v", err)
	}
	gateway.alter = true
	if _, err := mainOps.Search(ctx, gateway, "project", root, "Edited", options); err == nil {
		t.Fatal("accepted a gateway snapshot with a different fingerprint")
	}
}

func TestReferenceSearchParity(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	root := searchFixture(t)
	env := referenceAgentToolsEnv(t)
	run := func(args ...string) (string, error) {
		cmd := exec.Command(binary, args...)
		cmd.Dir = root
		cmd.Env = env
		var out, stderr bytes.Buffer
		cmd.Stdout = &out
		cmd.Stderr = &stderr
		err := cmd.Run()
		if err != nil {
			return stderr.String(), fmt.Errorf("%v: %s", err, stderr.String())
		}
		return out.String(), nil
	}
	version, err := run("--version")
	if err != nil || strings.TrimSpace(version) != "agent-tools 2.0.0" {
		t.Fatalf("reference version %q: %v", version, err)
	}
	// Distinct whole-second times make the reference file ranking deterministic.
	if err := os.Chtimes(filepath.Join(root, "notes.txt"), time.Unix(100, 0), time.Unix(100, 0)); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(root, "code.go"), time.Unix(200, 0), time.Unix(200, 0)); err != nil {
		t.Fatal(err)
	}
	if out, err := run("index"); err != nil {
		t.Fatalf("reference index: %s %v", out, err)
	}
	gateway := &searchIndexGateway{indexes: map[string]storage.CodeIndex{}}
	for _, tc := range []struct {
		query, kind, file string
		limit             int
	}{
		{"Find", "symbol", "", 20}, {"find", "symbol", "", 2}, {"F_nd", "symbol", "", 20}, {"%", "symbol", "", 2}, {"Find", "symbol", "code", 20}, {"notes", "file", "", 20}, {".", "file", "", 20},
	} {
		args := []string{"search", tc.query, "--type", tc.kind, "--limit", fmt.Sprint(tc.limit)}
		if tc.file != "" {
			args = append(args, "--file", tc.file)
		}
		want, refErr := run(args...)
		got, err := Search(context.Background(), gateway, "project", root, tc.query, SearchOptions{Type: tc.kind, File: &tc.file, Limit: tc.limit})
		if err != nil || refErr != nil || got != want {
			t.Errorf("%v: got %q (%v), reference %q (%v)", args, got, err, want, refErr)
		}
	}
	for _, name := range []string{"Find", "Finding", "ind"} {
		want, refErr := run("symbol", name)
		got, err := SymbolLookup(context.Background(), gateway, "project", root, name, "")
		if err != nil || refErr != nil || got != want {
			t.Errorf("symbol %q: got %q (%v), reference %q (%v)", name, got, err, want, refErr)
		}
	}
}
