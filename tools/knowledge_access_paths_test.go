package tools

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	projectid "github.com/nitecon/amux/identity/project"
)

func TestObserveKnowledgePathsUsesOnlyExistingBoundIndex(t *testing.T) {
	root := t.TempDir()
	ops := CheckoutTools{Git: &checkoutFixtureGit{}}
	writeFixture(t, root, "src/a.go", "package a\nfunc A() {}\n")
	writeFixture(t, root, "unindexed.txt", "outside snapshot\n")
	gateway := &knowledgeReadAccessGateway{localReferenceGateway: &localReferenceGateway{}}
	ops.ObserveKnowledgePaths(t.Context(), gateway, "local", root, []string{"src/a.go"})
	if gateway.index != nil || len(gateway.requests) != 0 {
		t.Fatal("observation built an index")
	}
	if _, err := Index(t.Context(), gateway, "local", root); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, root, "after.txt", "new file\n")
	outside := filepath.Join(t.TempDir(), "outside.go")
	if err := os.WriteFile(outside, []byte("package x"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "escape.go")
	_ = os.Symlink(outside, link)
	ops.ObserveKnowledgePaths(t.Context(), gateway, "local", root, []string{"src/a.go", filepath.Join(root, "src/a.go"), "after.txt", outside, link, "missing.go"})
	if len(gateway.requests) != 1 || len(gateway.requests[0].Resources) != 1 || !gateway.requests[0].Increment {
		t.Fatalf("requests %+v", gateway.requests)
	}
	checkout, err := projectid.FromParts(root, "")
	if err != nil {
		t.Fatal(err)
	}
	public, err := localGraphNamespace(checkout.Directory)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := gateway.requests[0].Resources[0], "repo://"+public+"/src/a.go"; got != want {
		t.Fatalf("got %q want %q", got, want)
	}
	ops.ObserveKnowledgePaths(t.Context(), gateway, "other", root, []string{"src/a.go"})
	ops.ObserveKnowledgePaths(t.Context(), gateway, "local", t.TempDir(), []string{"src/a.go"})
	if len(gateway.requests) != 1 {
		t.Fatalf("mismatched binding counted: %+v", gateway.requests)
	}
	t.Setenv("AGENT_TOOLS_OBSERVE", "off")
	ops.ObserveKnowledgePaths(t.Context(), gateway, "local", root, []string{"src/a.go"})
	if len(gateway.requests) != 1 {
		t.Fatal("disabled observation counted")
	}
	t.Setenv("AGENT_TOOLS_OBSERVE", "")
	gateway.err = errors.New("unavailable")
	ops.ObserveKnowledgePaths(t.Context(), gateway, "local", root, []string{"src/a.go"})
}

func TestKnowledgeGraphCountsOnlySuccessfulRoot(t *testing.T) {
	root := t.TempDir()
	ops := CheckoutTools{Git: &checkoutFixtureGit{}}
	writeFixture(t, root, "src/a.go", "package a\nfunc A() {}\n")
	gateway := &knowledgeReadAccessGateway{localReferenceGateway: &localReferenceGateway{}}
	if _, err := ops.Graph(t.Context(), gateway, "local", root, "missing", GraphOptions{Depth: 1, Limit: 10}); err == nil || len(gateway.requests) != 0 {
		t.Fatalf("missing graph err=%v requests=%+v", err, gateway.requests)
	}
	checkout, err := projectid.FromParts(root, "")
	if err != nil {
		t.Fatal(err)
	}
	public, err := localGraphNamespace(checkout.Directory)
	if err != nil {
		t.Fatal(err)
	}
	uri := "repo://" + public + "/src/a.go"
	if _, err := ops.Graph(t.Context(), gateway, "local", root, uri, GraphOptions{Depth: 1, Limit: 10}); err != nil {
		t.Fatal(err)
	}
	if _, err := ops.Refs(t.Context(), gateway, "local", root, uri, 10, false); err != nil {
		t.Fatal(err)
	}
	if len(gateway.requests) != 2 {
		t.Fatalf("requests=%+v", gateway.requests)
	}
	for _, request := range gateway.requests {
		if len(request.Resources) != 1 || request.Resources[0] != uri {
			t.Fatalf("request=%+v", request)
		}
	}
}
