package tools

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestKnowledgeDocumentImportedFrontmatterAndRange(t *testing.T) {
	metadata := json.RawMessage(`{"tables":{"resources":{"columns":["description"],"rows":[[{"type":"text","value":"Details"}]]},"resource_versions":{"columns":["raw_metadata"],"rows":[[{"type":"text","value":"type: Service\nx-count: 9007199254740993\n"}]]}}}`)
	snapshot := &KnowledgeSnapshot{Resources: []KnowledgeResource{{URI: "okf://fixture/service", Title: "Service", Kind: "Service", Authority: "repository", OriginKind: "repository", OriginID: "bundle", Metadata: metadata, Body: "# Service\n\n## Details\nStored body.\n", HasDocument: true}}}
	want := "---\ntype: Service\nx-count: 9007199254740993\n---\n# Service\n\n## Details\nStored body.\n"
	got, err := snapshot.Document("Service")
	if err != nil || got != want {
		t.Fatalf("document %q: %v", got, err)
	}
	got, err = snapshot.ReadDocument(context.Background(), "Service", "2:3")
	if err != nil || got != "type: Service\nx-count: 9007199254740993\n" {
		t.Fatalf("range %q: %v", got, err)
	}
	got, err = snapshot.SectionDocument(context.Background(), "Service", "Details")
	if err != nil || got != "## Details\nStored body.\n" {
		t.Fatalf("section %q: %v", got, err)
	}
	got, err = snapshot.Card(t.Context(), "Service")
	if err != nil || !strings.Contains(got, "Details") || !strings.Contains(got, "Stored body.") {
		t.Fatalf("card %q: %v", got, err)
	}
	snapshot.Resources = append(snapshot.Resources, KnowledgeResource{URI: "okf://fixture/other", Title: "okf://fixture/service", Body: "other"})
	got, err = snapshot.Document("okf://fixture/service")
	if err != nil || got != want {
		t.Fatalf("exact URI priority %q: %v", got, err)
	}
	if _, err = snapshot.Document("absent"); err == nil {
		t.Fatal("missing resource accepted")
	}
}

func TestKnowledgeDocumentPinnedAuthoredRead(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	writeFixture(t, root, ".agents/knowledge/a.md", "---\ntype: Service\ntitle: Alpha Service\n---\n# Alpha Service\n\n## Details\nOriginal content.\n")
	env := referenceAgentToolsEnv(t)
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(binary, args...)
		cmd.Dir = root
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("reference %v: %q %v", args, out, err)
		}
		return string(out)
	}
	run("index")
	snapshot, err := LoadKnowledgeSnapshot(t.Context(), &localReferenceGateway{}, "local", root, nil)
	if err != nil {
		t.Fatal(err)
	}
	item, err := snapshot.Resolve("Alpha Service")
	if err != nil || item == nil {
		t.Fatalf("resolve %+v %v", item, err)
	}
	for _, tc := range []struct {
		name string
		got  func() (string, error)
		args []string
	}{
		{"read", func() (string, error) { return snapshot.ReadDocument(t.Context(), item.URI, "") }, []string{"read", item.URI}},
		{"range", func() (string, error) { return snapshot.ReadDocument(t.Context(), item.URI, "2:5") }, []string{"read", "--lines=2:5", item.URI}},
		{"outline", func() (string, error) { return snapshot.OutlineDocument(t.Context(), item.URI) }, []string{"doc", "outline", item.URI}},
		{"section", func() (string, error) { return snapshot.SectionDocument(t.Context(), item.URI, "Details") }, []string{"doc", "section", item.URI, "Details"}},
	} {
		got, err := tc.got()
		want := run(tc.args...)
		if err != nil || got != want {
			t.Fatalf("%s native=%q pinned=%q err=%v", tc.name, got, want, err)
		}
	}
}

func TestKnowledgeAuthorityPinnedResolution(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	writeFixture(t, root, ".agents/knowledge/a.md", "---\ntype: Service\ntitle: Shared\n---\n# Shared\nRepository assertion.\n")
	writeFixture(t, root, "service.go", "package service\nfunc Shared() {}\n")
	env := referenceAgentToolsEnv(t)
	run := func(args ...string) ([]byte, error) {
		cmd := exec.Command(binary, args...)
		cmd.Dir = root
		cmd.Env = env
		return cmd.CombinedOutput()
	}
	if out, err := run("index"); err != nil {
		t.Fatalf("reference index: %s %v", out, err)
	}
	out, err := run("get", "Shared")
	if err != nil || !strings.Contains(string(out), "Repository assertion.") {
		t.Fatalf("reference authority: %s %v", out, err)
	}
	snapshot, err := LoadKnowledgeSnapshot(t.Context(), &localReferenceGateway{}, "local", root, nil)
	if err != nil {
		t.Fatal(err)
	}
	item, err := snapshot.Resolve("Shared")
	if err != nil || item == nil || item.Authority != "repository" || !strings.Contains(item.Body, "Repository assertion.") {
		t.Fatalf("native authority: %+v %v", item, err)
	}
	graph, err := snapshot.Graph(t.Context(), "Shared", GraphOptions{Depth: 1, Limit: 20})
	if err != nil || !strings.Contains(graph, item.URI) {
		t.Fatalf("native graph: %q %v", graph, err)
	}
	if _, err = snapshot.Document("Shared"); err == nil {
		t.Fatal("virtual read must retain multi-match ambiguity")
	}
	writeFixture(t, root, ".agents/knowledge/b.md", "---\ntype: Service\ntitle: Shared\n---\n# Shared\nAnother assertion.\n")
	if out, err := run("index"); err != nil {
		t.Fatalf("reference reindex: %s %v", out, err)
	}
	if out, err := run("get", "Shared"); err == nil || !strings.Contains(string(out), "ambiguous") {
		t.Fatalf("reference same-tier ambiguity: %s %v", out, err)
	}
	snapshot, err = LoadKnowledgeSnapshot(t.Context(), &localReferenceGateway{}, "local", root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = snapshot.Resolve("Shared"); err == nil {
		t.Fatal("same-authority ambiguity accepted")
	}
}
