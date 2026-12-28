package tools

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestCheckoutAuthoredKnowledgeUsesSelectedRootAndFreshFiles(t *testing.T) {
	root1, root2 := t.TempDir(), t.TempDir()
	for _, tc := range []struct{ root, title string }{{root1, "First Service"}, {root2, "Second Service"}} {
		writeFixture(t, tc.root, ".agents/knowledge/service.md", "---\ntype: Service\ntitle: "+tc.title+"\n---\n# "+tc.title+"\n")
	}
	gateway := &localReferenceGateway{}
	ops := CheckoutTools{Git: &checkoutFixtureGit{}}
	first, err := ops.loadAuthoredKnowledge(t.Context(), gateway, "local", root1)
	if err != nil {
		t.Fatal(err)
	}
	doc, uri, err := first.Resolve("First Service")
	if err != nil || doc == nil || !strings.Contains(uri, "/.agents/knowledge/service.md") {
		t.Fatalf("first=%+v %q %v", doc, uri, err)
	}
	second, err := ops.loadAuthoredKnowledge(t.Context(), gateway, "local", root2)
	if err != nil {
		t.Fatal(err)
	}
	if doc, _, err := second.Resolve("First Service"); err != nil || doc != nil {
		t.Fatalf("cross-checkout=%+v %v", doc, err)
	}
	if _, err := second.GraphAuthored(t.Context(), uri, GraphOptions{Depth: 1, Limit: 20}); err == nil {
		t.Fatal("foreign URI accepted")
	}
	writeFixture(t, root1, ".agents/knowledge/service.md", "---\ntype: Service\ntitle: Edited Service\n---\n# Edited Service\n")
	fresh, err := ops.loadAuthoredKnowledge(t.Context(), gateway, "local", root1)
	if err != nil {
		t.Fatal(err)
	}
	if doc, _, err := fresh.Resolve("Edited Service"); err != nil || doc == nil {
		t.Fatalf("edited=%+v %v", doc, err)
	}
	if doc, _, err := fresh.Resolve("First Service"); err != nil || doc != nil {
		t.Fatalf("stale=%+v %v", doc, err)
	}
	if _, err := ops.loadAuthoredKnowledge(t.Context(), gateway, "foreign", root1); err == nil {
		t.Fatal("unknown selected gateway project accepted")
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ops.loadAuthoredKnowledge(canceled, gateway, "local", root1); err == nil {
		t.Fatal("canceled lookup succeeded")
	}
}

func TestCheckoutAuthoredKnowledgeRejectsBundleOutsideCheckout(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	ops := CheckoutTools{Git: &checkoutFixtureGit{}}
	writeFixture(t, outside, "document.md", "---\ntype: Service\n---\ncontent\n")
	if err := os.Mkdir(filepath.Join(root, ".agents"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, ".agents", "knowledge")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if _, err := ops.loadAuthoredKnowledge(t.Context(), &localReferenceGateway{}, "local", root); err == nil {
		t.Fatal("outside bundle accepted")
	}
}

func TestCheckoutAuthoredKnowledgeReference(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	writeFixture(t, root, ".agents/knowledge/a.md", "---\ntype: Service\ntitle: Alpha Service\n---\n# Alpha Service\n[beta](b.md)\n[missing](missing.md)\n[site](https://example.invalid)\n")
	writeFixture(t, root, ".agents/knowledge/b.md", "---\ntype: Service\ntitle: Beta Service\n---\n# Beta Service\n")
	env := referenceAgentToolsEnv(t)
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(binary, args...)
		cmd.Dir, cmd.Env = root, env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("reference %v: %s %v", args, out, err)
		}
		return string(out)
	}
	run("index")
	knowledge, err := LoadCheckoutAuthoredKnowledge(t.Context(), &localReferenceGateway{}, "local", root)
	if err != nil {
		t.Fatal(err)
	}
	doc, uri, err := knowledge.Resolve("Alpha Service")
	if err != nil || doc == nil {
		t.Fatalf("resolve=%+v %v", doc, err)
	}
	if got, ok, err := knowledge.AuthoredKnowledgeDocument(uri); err != nil || !ok || got != run("read", uri) {
		t.Fatalf("read native=%q found=%v err=%v", got, ok, err)
	}
	for _, tc := range []struct {
		query, direction string
		depth, limit     int
	}{{uri, "out", 1, 20}, {"Beta Service", "in", 1, 20}, {uri, "both", 2, 1}, {uri, "out", 0, 20}} {
		want := run("graph", tc.query, "--direction", tc.direction, "--depth", strconv.Itoa(tc.depth), "--limit", strconv.Itoa(tc.limit))
		got, err := knowledge.GraphAuthored(t.Context(), tc.query, GraphOptions{Direction: tc.direction, Depth: tc.depth, Limit: tc.limit})
		if err != nil || got != want {
			t.Fatalf("graph %+v native=%q reference=%q err=%v", tc, got, want, err)
		}
	}
}
