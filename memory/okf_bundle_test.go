package memory

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nitecon/amux/storage"
)

func TestCurrentOKFBundleScopedReadsAndIndex(t *testing.T) {
	gateway, _, record := structuredFixture(t)
	bundle, err := LoadOKFCurrentBundle(t.Context(), gateway, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	doc, err := bundle.Document(record.ID[:8])
	if err != nil || !strings.Contains(doc, "type:") {
		t.Fatalf("document=%q err=%v", doc, err)
	}
	got, err := bundle.Read(t.Context(), "/memories/"+record.ID+".md")
	if err != nil || got != doc {
		t.Fatalf("read=%q err=%v", got, err)
	}
	entries, err := bundle.List(t.Context(), "/memories/")
	if err != nil || len(entries) != 1 || entries[0].Path != "/memories/"+record.ID+".md" {
		t.Fatalf("entries=%+v err=%v", entries, err)
	}
	index, err := bundle.Index(t.Context(), nil, nil)
	if err != nil || !strings.Contains(index, record.ID) {
		t.Fatalf("index=%q err=%v", index, err)
	}
	if _, err := bundle.Read(t.Context(), "/log.md"); err == nil {
		t.Fatal("history unexpectedly available")
	}
	if _, err := bundle.Document("ffff"); err == nil {
		t.Fatal("missing memory accepted")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := bundle.Index(ctx, nil, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation: %v", err)
	}
	other, err := LoadOKFCurrentBundle(t.Context(), gateway, "beta")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.Document(record.ID); err == nil {
		t.Fatal("foreign scope visible")
	}
}

func TestCurrentOKFBundlePlainRecordsAndAmbiguity(t *testing.T) {
	const a = "aaaaaaaa-0000-4000-8000-000000000001"
	const b = "aaaaaaaa-0000-4000-8000-000000000002"
	bundle := &OKFCurrentBundle{project: "alpha", records: []storage.GatewayMemory{{ID: a, Content: "plain"}, {ID: b, Content: "other"}}}
	if _, err := bundle.Document(a); !errors.Is(err, ErrRecordNoOKF) {
		t.Fatalf("plain document: %v", err)
	}
	if _, err := bundle.Document("aaaaaaaa"); err == nil {
		t.Fatal("ambiguous prefix accepted")
	}
	index, err := bundle.Index(t.Context(), nil, nil)
	if err != nil || !strings.Contains(index, "_No concepts._") {
		t.Fatalf("index=%q err=%v", index, err)
	}
	entries, err := bundle.List(t.Context(), "/memories/")
	if err != nil || len(entries) != 2 {
		t.Fatalf("entries=%v err=%v", entries, err)
	}
}

func TestCurrentOKFBundleMemoryURIScope(t *testing.T) {
	const id = "aaaaaaaa-0000-4000-8000-000000000001"
	project := &OKFCurrentBundle{project: "alpha space", records: []storage.GatewayMemory{{ID: id}}}
	slashProject := &OKFCurrentBundle{project: "alpha/team", records: []storage.GatewayMemory{{ID: id}}}
	global := &OKFCurrentBundle{project: GlobalScopeIdent, records: []storage.GatewayMemory{{ID: id}}}
	for _, test := range []struct {
		bundle *OKFCurrentBundle
		uri    string
		valid  bool
	}{
		{project, "memory://project/alpha%20space/" + id, true},
		{slashProject, "memory://project/alpha/team/" + id, true},
		{slashProject, "memory://project/alpha%2Fteam/" + id, true},
		{global, "memory://global/" + id, true},
		{project, "memory://project/other/" + id, false},
		{project, "memory://global/" + id, false},
		{global, "memory://project/alpha%20space/" + id, false},
		{project, "memory://unscoped/" + id, false},
		{project, "memory://project/alpha%2/" + id, false},
		{project, "memory://project/alpha%20space/" + id + "/", false},
		{project, "memory://project/alpha%20space/", false},
	} {
		_, err := test.bundle.resolve(test.uri)
		if (err == nil) != test.valid {
			t.Errorf("%q: err=%v, want valid=%t", test.uri, err, test.valid)
		}
	}
}
func TestCurrentOKFBundlePinnedIndexAndListing(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_MEMORY")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_MEMORY not set")
	}
	gateway, _, record := structuredFixture(t)
	bundle, err := LoadOKFCurrentBundle(t.Context(), gateway, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	document, err := bundle.Document(record.ID)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	input := filepath.Join(root, "input.md")
	if err := os.WriteFile(input, []byte(document), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(binary, args...)
		cmd.Dir = root
		cmd.Env = isolatedReferenceMemoryEnv(root)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("reference %v: %v: %s", args, err, out)
		}
		return string(out)
	}
	run("okf", "put", "--file", input, record.ID)
	uri := "okf+memory://project/alpha/"
	pinned := run("okf", "index", uri)
	native, err := bundle.Index(t.Context(), nil, nil)
	if err != nil || native != pinned {
		t.Fatalf("index mismatch\nnative=%s\npinned=%s\nerr=%v", native, pinned, err)
	}
	pinned = run("okf", "list", uri, "/memories/")
	entries, err := bundle.List(t.Context(), "/memories/")
	if err != nil || MarshalOKFBundleEntries(entries) != pinned {
		t.Fatalf("list mismatch native=%s pinned=%s err=%v", MarshalOKFBundleEntries(entries), pinned, err)
	}
}
