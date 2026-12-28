package tools

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nitecon/amux/storage"
)

type bundleImportGateway struct {
	searchIndexGateway
	saves    int
	projects int
	remote   string
	kind     string
}

func bundleImportCheckoutTools(t *testing.T, ignored bool) CheckoutTools {
	t.Helper()
	return CheckoutTools{
		Git: &checkoutFixtureGit{origin: "https://github.com/example/search", revision: strings.Repeat("a", 40)},
		CheckIgnored: func(ctx context.Context, _ string, paths []string) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			actual := make([]string, 0, len(paths))
			for _, path := range paths {
				actual = append(actual, filepath.ToSlash(path))
			}
			slices.Sort(actual)
			if want := []string{".agents/knowledge/first.md", ".agents/knowledge/sub/second.md"}; !slices.Equal(actual, want) {
				return fmt.Errorf("ignore check paths = %q, want %q", actual, want)
			}
			if ignored {
				return errors.New("a knowledge import file is Git-ignored")
			}
			return nil
		},
	}
}

func (g *bundleImportGateway) Projects(context.Context) ([]storage.ProjectOverview, error) {
	g.projects++
	kind := g.kind
	if kind == "" {
		kind = "repo"
	}
	return []storage.ProjectOverview{{Project: storage.Project{Ident: "project", Kind: kind, CanonicalRemote: &g.remote}}}, nil
}

func TestKnowledgeBundleImportHonorsGitIgnore(t *testing.T) {
	checkKnowledgeBundleImportHonorsGitIgnore(t, false)
}

func TestKnowledgeBundleImportNativeGitIgnore(t *testing.T) {
	requireKnowledgeGitIntegration(t)
	checkKnowledgeBundleImportHonorsGitIgnore(t, true)
}

func checkKnowledgeBundleImportHonorsGitIgnore(t *testing.T, native bool) {
	t.Helper()
	for _, rule := range []string{".agents/knowledge/\n", "*.md\n"} {
		t.Run(strings.TrimSpace(rule), func(t *testing.T) {
			var root string
			var ops CheckoutTools
			if native {
				root = searchFixture(t)
			} else {
				root = t.TempDir()
				ops = bundleImportCheckoutTools(t, true)
			}
			source := bundleImportSource(t)
			ignore := filepath.Join(root, ".gitignore")
			if err := os.WriteFile(ignore, []byte(rule), 0600); err != nil {
				t.Fatal(err)
			}
			gateway := &bundleImportGateway{searchIndexGateway: searchIndexGateway{indexes: map[string]storage.CodeIndex{}}, remote: "github.com/example/search"}
			for _, apply := range []bool{false, true} {
				_, err := ops.ImportKnowledgeBundle(t.Context(), gateway, "project", root, source, apply)
				if err == nil || !strings.Contains(err.Error(), "Git-ignored") {
					t.Fatalf("apply=%v error=%v", apply, err)
				}
			}
			if _, err := os.Stat(filepath.Join(root, ".agents")); !os.IsNotExist(err) {
				t.Fatalf("checkout modified: %v", err)
			}
			if data, err := os.ReadFile(ignore); err != nil || string(data) != rule {
				t.Fatalf("ignore changed: %q %v", data, err)
			}
			if gateway.saves != 0 {
				t.Fatalf("published %d indexes", gateway.saves)
			}
		})
	}
}

func TestKnowledgeBundleImportCanceledBeforeGateway(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	gateway := &bundleImportGateway{}
	if _, err := ImportKnowledgeBundle(ctx, gateway, "project", ".", "source", false); !errors.Is(err, context.Canceled) {
		t.Fatalf("error=%v", err)
	}
	if gateway.projects != 0 {
		t.Fatalf("called gateway %d times", gateway.projects)
	}
}
func (g *bundleImportGateway) SaveCodeIndex(ctx context.Context, index storage.CodeIndex) error {
	g.saves++
	return g.searchIndexGateway.SaveCodeIndex(ctx, index)
}
func bundleImportSource(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "sub"), 0700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"first.md": "---\r\ntype: Guide\r\ntitle: First\r\nx-exact: 9007199254740993\r\n---\r\n# First\r\n[second](/sub/second.md)\r\n", "sub/second.md": "---\ntype: Guide\ntitle: Second\n---\n# Second\n"} {
		if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(name)), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}
func TestKnowledgeBundleImportPreviewApplyAndIsolation(t *testing.T) {
	root := t.TempDir()
	ops := bundleImportCheckoutTools(t, false)
	source := bundleImportSource(t)
	g := &bundleImportGateway{searchIndexGateway: searchIndexGateway{indexes: map[string]storage.CodeIndex{}}, remote: "github.com/example/search"}
	output, err := ops.ImportKnowledgeBundle(t.Context(), g, "project", root, source, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output, ".agents/knowledge/first.md") || !strings.Contains(output, "Preview: 2 concepts") || g.saves != 0 {
		t.Fatalf("preview=%q saves=%d", output, g.saves)
	}
	if _, err := os.Stat(filepath.Join(root, ".agents")); !os.IsNotExist(err) {
		t.Fatalf("preview changed checkout: %v", err)
	}
	output, err = ops.ImportKnowledgeBundle(t.Context(), g, "project", root, source, true)
	if err != nil || !strings.Contains(output, "Imported 2 concepts") {
		t.Fatalf("apply=%q err=%v", output, err)
	}
	expected, err := os.ReadFile(filepath.Join(source, "first.md"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(root, ".agents/knowledge/first.md"))
	if err != nil || string(got) != string(expected) {
		t.Fatalf("bytes=%q err=%v", got, err)
	}
	snapshot, err := ops.LoadKnowledgeSnapshot(t.Context(), g, "project", root, nil)
	if err != nil {
		t.Fatal(err)
	}
	found, err := snapshot.Resolve("First")
	if err != nil || !strings.Contains(output, found.URI) {
		t.Fatalf("URI=%+v output=%s err=%v", found, output, err)
	}
	graph, err := snapshot.Graph(t.Context(), found.URI, GraphOptions{Direction: "out", Depth: 1, Limit: 20})
	if err != nil || !strings.Contains(graph, "sub/second.md") {
		t.Fatalf("graph=%q err=%v", graph, err)
	}
	if _, err := ops.ImportKnowledgeBundle(t.Context(), g, "project", root, source, true); err == nil {
		t.Fatal("overwrote existing files")
	}
	again, _ := os.ReadFile(filepath.Join(root, ".agents/knowledge/first.md"))
	if string(again) != string(expected) {
		t.Fatal("existing file changed")
	}
	second := t.TempDir()
	secondOut, err := ops.ImportKnowledgeBundle(t.Context(), g, "project", second, source, false)
	if err != nil || !strings.Contains(secondOut, "Preview: 2 concepts") {
		t.Fatalf("second=%q err=%v", secondOut, err)
	}
	if _, err := os.Stat(filepath.Join(second, ".agents")); !os.IsNotExist(err) {
		t.Fatalf("second checkout modified: %v", err)
	}
	bad := *g
	bad.remote = "github.com/example/other"
	if _, err := ops.ImportKnowledgeBundle(t.Context(), &bad, "project", second, source, true); err == nil {
		t.Fatal("wrong remote accepted")
	}
	bad = *g
	bad.kind = "adhoc"
	if _, err := ops.ImportKnowledgeBundle(t.Context(), &bad, "project", second, source, true); err == nil {
		t.Fatal("non-repository project accepted")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := ops.ImportKnowledgeBundle(ctx, g, "project", second, source, true); err == nil {
		t.Fatal("cancellation ignored")
	}
}
func TestKnowledgeBundleImportSymlinkOrigin(t *testing.T) {
	root := t.TempDir()
	ops := CheckoutTools{
		Git: &checkoutFixtureGit{origin: "https://github.com/example/search"},
		CheckIgnored: func(ctx context.Context, _ string, paths []string) error {
			for _, path := range paths {
				if !strings.HasPrefix(filepath.ToSlash(path), "actual/") {
					return fmt.Errorf("ignore check did not use the symlink's physical destination: %s", path)
				}
			}
			return ctx.Err()
		},
	}
	source := bundleImportSource(t)
	g := &bundleImportGateway{searchIndexGateway: searchIndexGateway{indexes: map[string]storage.CodeIndex{}}, remote: "github.com/example/search"}
	if err := os.MkdirAll(filepath.Join(root, ".agents"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "actual"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "actual"), filepath.Join(root, ".agents", "knowledge")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	out, err := ops.ImportKnowledgeBundle(t.Context(), g, "project", root, source, true)
	if err != nil || !strings.Contains(out, "/actual/first.md") {
		t.Fatalf("out=%q err=%v", out, err)
	}
	if _, err := os.Stat(filepath.Join(root, "actual", "first.md")); err != nil {
		t.Fatal(err)
	}
	other := t.TempDir()
	outside := t.TempDir()
	if err := os.MkdirAll(filepath.Join(other, ".agents"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(other, ".agents", "knowledge")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	ops.CheckIgnored = func(context.Context, string, []string) error {
		t.Fatal("escaping destination reached the Git ignore check")
		return nil
	}
	if _, err := ops.ImportKnowledgeBundle(t.Context(), g, "project", other, source, true); err == nil || !strings.Contains(err.Error(), "outside the selected checkout") {
		t.Fatalf("escaping destination error = %v, want checkout containment error", err)
	}
	entries, err := os.ReadDir(outside)
	if err != nil || len(entries) != 0 {
		t.Fatalf("outside changed: %v %v", entries, err)
	}
}

func TestKnowledgeBundleImportPreflightsAllPaths(t *testing.T) {
	root := t.TempDir()
	ops := bundleImportCheckoutTools(t, false)
	source := bundleImportSource(t)
	g := &bundleImportGateway{searchIndexGateway: searchIndexGateway{indexes: map[string]storage.CodeIndex{}}, remote: "github.com/example/search"}
	if err := os.MkdirAll(filepath.Join(root, ".agents/knowledge/sub"), 0700); err != nil {
		t.Fatal(err)
	}
	collision := filepath.Join(root, ".agents/knowledge/sub/second.md")
	if err := os.WriteFile(collision, []byte("untouched"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ops.ImportKnowledgeBundle(t.Context(), g, "project", root, source, true); err == nil {
		t.Fatal("collision accepted")
	}
	if _, err := os.Stat(filepath.Join(root, ".agents/knowledge/first.md")); !os.IsNotExist(err) {
		t.Fatalf("partial import: %v", err)
	}
	if got, err := os.ReadFile(collision); err != nil || string(got) != "untouched" {
		t.Fatalf("collision changed: %q %v", got, err)
	}
	duplicate := bundleImportSource(t)
	if err := os.Symlink(filepath.Join(duplicate, "first.md"), filepath.Join(duplicate, "alias.md")); err == nil {
		if _, err := ops.ImportKnowledgeBundle(t.Context(), g, "project", root, duplicate, false); err == nil || !strings.Contains(err.Error(), "duplicate source") {
			t.Fatalf("duplicate source error=%v", err)
		}
	}
}

func TestKnowledgeBundleImportRejectsEscapingSourceSymlink(t *testing.T) {
	root := t.TempDir()
	ops := bundleImportCheckoutTools(t, false)
	ops.CheckIgnored = func(context.Context, string, []string) error {
		t.Fatal("escaping source reached the Git ignore check")
		return nil
	}
	source := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.md")
	if err := os.WriteFile(outside, []byte("---\ntype: Guide\ntitle: Outside\n---\nbody\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(source, "escape.md")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	gateway := &bundleImportGateway{searchIndexGateway: searchIndexGateway{indexes: map[string]storage.CodeIndex{}}, remote: "github.com/example/search"}
	if _, err := ops.ImportKnowledgeBundle(t.Context(), gateway, "project", root, source, true); err == nil {
		t.Fatal("accepted source symlink escaping bundle")
	}
	if _, err := os.Stat(filepath.Join(root, ".agents")); !os.IsNotExist(err) {
		t.Fatalf("destination created: %v", err)
	}
	if gateway.saves != 0 {
		t.Fatalf("published %d indexes", gateway.saves)
	}
}
func TestKnowledgeBundleImportPinnedSourceValidation(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set")
	}
	source := bundleImportSource(t)
	root := searchFixture(t)
	cmd := exec.Command(binary, "okf", "validate", source)
	cmd.Dir = root
	cmd.Env = referenceAgentToolsEnv(t)
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "2 concepts") {
		t.Fatalf("reference=%s err=%v", out, err)
	}
	g := &bundleImportGateway{searchIndexGateway: searchIndexGateway{indexes: map[string]storage.CodeIndex{}}, remote: "github.com/example/search"}
	if _, err := ImportKnowledgeBundle(t.Context(), g, "project", root, source, true); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"first.md", "sub/second.md"} {
		a, err := os.ReadFile(filepath.Join(source, filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(filepath.Join(root, ".agents/knowledge", filepath.FromSlash(name)))
		if err != nil || string(a) != string(b) {
			t.Fatalf("%s content=%q err=%v", name, b, err)
		}
	}
}
