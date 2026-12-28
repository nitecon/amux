package tools

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nitecon/amux/storage"
)

type knowledgeReadAccessGateway struct {
	*localReferenceGateway
	requests []KnowledgeAccessRequest
	err      error
	deadline time.Time
}

func (g *knowledgeReadAccessGateway) KnowledgeAccess(ctx context.Context, project string, request KnowledgeAccessRequest) (*KnowledgeAccessResponse, error) {
	g.deadline, _ = ctx.Deadline()
	if g.err != nil {
		return nil, g.err
	}
	if project != "local" {
		return nil, errors.New("wrong project")
	}
	g.requests = append(g.requests, request)
	response := &KnowledgeAccessResponse{Resources: make(map[string]KnowledgeAccessValue, len(request.Resources))}
	for _, uri := range request.Resources {
		response.Resources[uri] = KnowledgeAccessValue{AccessCount: int64(len(g.requests)), BaselineKnown: len(g.requests) > 1}
	}
	return response, nil
}

func readAccessSnapshot(gateway *knowledgeReadAccessGateway) *KnowledgeSnapshot {
	return &KnowledgeSnapshot{
		Resources: []KnowledgeResource{{URI: "repo://local/docs/guide.md", Kind: "Guide", Title: "Guide", Status: "stable", Authority: "repository", OriginKind: "repository", OriginID: "fixture", Body: "# Guide\nneedle text\n", HasDocument: true}},
		index:     &storage.CodeIndex{ProjectIdent: "local"},
		access:    gateway,
		graph:     &codeGraph{resources: map[string]struct{}{"repo://local/docs/guide.md": {}}},
	}
}

func TestKnowledgeReadOperationsCountOnlySuccessfulVirtualResources(t *testing.T) {
	gateway := &knowledgeReadAccessGateway{localReferenceGateway: &localReferenceGateway{}}
	snapshot := readAccessSnapshot(gateway)

	if _, err := snapshot.Document("repo://local/docs/guide.md"); err != nil || len(gateway.requests) != 0 {
		t.Fatalf("pure Document counted access: requests=%d err=%v", len(gateway.requests), err)
	}
	if _, err := snapshot.ReadDocument(t.Context(), "repo://local/docs/guide.md", "2:1"); err == nil || len(gateway.requests) != 0 {
		t.Fatalf("invalid range counted access: requests=%d err=%v", len(gateway.requests), err)
	}
	if _, err := snapshot.ReadDocument(t.Context(), "repo://local/docs/guide.md", "1"); err != nil {
		t.Fatal(err)
	}
	if _, err := snapshot.OutlineDocument(t.Context(), "repo://local/docs/guide.md"); err != nil {
		t.Fatal(err)
	}
	if _, err := snapshot.SectionDocument(t.Context(), "repo://local/docs/guide.md", "missing"); err == nil {
		t.Fatal("missing section unexpectedly succeeded")
	}
	if len(gateway.requests) != 2 {
		t.Fatalf("successful virtual reads recorded %d accesses, want 2", len(gateway.requests))
	}
	for _, request := range gateway.requests {
		if !request.Increment || len(request.Resources) != 1 || request.Resources[0] != "repo://local/docs/guide.md" {
			t.Fatalf("access request = %+v", request)
		}
	}
}

func TestKnowledgeGraphCountsOnlyTheRequestedRoot(t *testing.T) {
	gateway := &knowledgeReadAccessGateway{localReferenceGateway: &localReferenceGateway{}}
	snapshot := readAccessSnapshot(gateway)
	if _, err := snapshot.Graph(t.Context(), "repo://local/docs/guide.md", GraphOptions{}); err != nil {
		t.Fatal(err)
	}
	if len(gateway.requests) != 1 || len(gateway.requests[0].Resources) != 1 || gateway.requests[0].Resources[0] != "repo://local/docs/guide.md" {
		t.Fatalf("graph counted non-root resources: %+v", gateway.requests)
	}
}

func TestKnowledgeCardDisplaysCountAndAccessFailureIsBestEffort(t *testing.T) {
	gateway := &knowledgeReadAccessGateway{localReferenceGateway: &localReferenceGateway{}}
	snapshot := readAccessSnapshot(gateway)
	snapshot.Resources[0].Title = "Guide · accesses: unavailable"
	card, err := snapshot.Card(t.Context(), "repo://local/docs/guide.md")
	if err != nil || !strings.Contains(card, "# Guide · accesses: unavailable") || !strings.Contains(card, " · accesses: 1 (baseline unknown)") {
		t.Fatalf("card=%q err=%v", card, err)
	}
	gateway.err = errors.New("access service unavailable")
	card, err = snapshot.Card(t.Context(), "repo://local/docs/guide.md")
	if err != nil || !strings.Contains(card, "accesses: unavailable") {
		t.Fatalf("card output was lost on best-effort count failure: card=%q err=%v", card, err)
	}
	local := readAccessSnapshot(nil)
	local.access = nil
	card, err = local.Card(t.Context(), "repo://local/docs/guide.md")
	if err != nil || !strings.Contains(card, "accesses: unavailable") {
		t.Fatalf("offline card=%q err=%v", card, err)
	}
	failedRead := readAccessSnapshot(gateway)
	text, err := failedRead.ReadDocument(t.Context(), "repo://local/docs/guide.md", "")
	if err != nil || text != "# Guide\nneedle text\n" {
		t.Fatalf("document output was lost on best-effort count failure: text=%q err=%v", text, err)
	}
}

func TestKnowledgeObserveOffSkipsAccessCounter(t *testing.T) {
	t.Setenv("AGENT_TOOLS_OBSERVE", " OFF ")
	gateway := &knowledgeReadAccessGateway{localReferenceGateway: &localReferenceGateway{}}
	snapshot := readAccessSnapshot(gateway)
	card, err := snapshot.Card(t.Context(), "repo://local/docs/guide.md")
	if err != nil || !strings.Contains(card, "accesses: unavailable") || len(gateway.requests) != 0 {
		t.Fatalf("observe=off card=%q requests=%d err=%v", card, len(gateway.requests), err)
	}
}

func TestKnowledgeSearchCountsOnlyReturnedUniqueResources(t *testing.T) {
	root := t.TempDir()
	ops := CheckoutTools{Git: &checkoutFixtureGit{}}
	for name, body := range map[string]string{
		".agents/knowledge/guide.md": "---\ntype: Guide\ntitle: Search guide\n---\n# Search guide\nneedletoken\n",
		"main.go":                    "package fixture\nfunc Needletoken() {}\n",
	} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	gateway := &knowledgeReadAccessGateway{localReferenceGateway: &localReferenceGateway{}}
	out, err := ops.Search(t.Context(), gateway, "local", root, "needletoken", SearchOptions{Type: "all", Limit: 20})
	if err != nil || !strings.Contains(out, "okf://") || !strings.Contains(out, "symbol") {
		t.Fatalf("all search=%q err=%v", out, err)
	}
	if len(gateway.requests) != 1 || !gateway.requests[0].Increment || len(gateway.requests[0].Resources) != 3 {
		t.Fatalf("counted duplicate or non-knowledge results: %+v", gateway.requests)
	}
	seen := map[string]bool{}
	for _, uri := range gateway.requests[0].Resources {
		if seen[uri] || !strings.Contains(out, uri) {
			t.Fatalf("counted duplicate or non-surfaced resource %q: output=%q request=%+v", uri, out, gateway.requests[0])
		}
		seen[uri] = true
	}
}

func TestKnowledgeAccessBookkeepingHasBoundedCallerContext(t *testing.T) {
	gateway := &knowledgeReadAccessGateway{localReferenceGateway: &localReferenceGateway{}}
	readAccessSnapshot(gateway).recordKnowledgeAccess(t.Context(), []string{"repo://local/docs/guide.md"})
	if gateway.deadline.IsZero() || time.Until(gateway.deadline) > 5*time.Second {
		t.Fatalf("bookkeeping deadline is not bounded: %v", gateway.deadline)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	parent, _ := ctx.Deadline()
	readAccessSnapshot(gateway).recordKnowledgeAccess(ctx, []string{"repo://local/docs/guide.md"})
	if gateway.deadline.After(parent) {
		t.Fatal("bookkeeping extended the caller deadline")
	}
	cancel()
	before := len(gateway.requests)
	readAccessSnapshot(gateway).recordKnowledgeAccess(ctx, []string{"repo://local/docs/guide.md"})
	if len(gateway.requests) != before {
		t.Fatal("canceled operation attempted bookkeeping")
	}
}
