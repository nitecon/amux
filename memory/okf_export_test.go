package memory

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"github.com/nitecon/amux/storage"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExportCurrentOKFIncludesPlainAndStoredWithoutMutation(t *testing.T) {
	ctx := t.Context()
	store := searchFixtureStore(t)
	gateway := &structuredFixtureTransport{store: store}
	plainBody, typ := "Plain source: useful conclusion", "user"
	tags := []string{"first", "second"}
	created, err := Push(ctx, store, "alpha", PushSource{}, []PushItem{{Content: &plainBody, MemoryType: &typ, Tags: &tags}})
	if err != nil {
		t.Fatal(err)
	}
	plainID := *created.Results[0].GatewayMemoryID
	before, _ := moveTestMemory(t, store, "alpha", plainID)
	item := importFixture("a36b4afa-be55-4436-8449-a9bb94df2372")
	imported, err := ImportCurrent(ctx, store, "alpha", ImportCurrentRequest{SourceNamespace: "fixture", SourceSHA256: strings.Repeat("a", 64), Memories: []ImportCurrentItem{item}})
	if err != nil || imported.Results[0].GatewayID == nil {
		t.Fatalf("import %+v %v", imported, err)
	}
	structuredID := *imported.Results[0].GatewayID
	stored, err := CurrentOKFDocument(ctx, gateway, "alpha", structuredID)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	preview, err := ExportCurrentOKF(ctx, gateway, "alpha", root, "bundle", nil, true)
	if err != nil || len(preview.Items) != 2 || !preview.DryRun {
		t.Fatalf("preview %+v %v", preview, err)
	}
	if _, err = os.Stat(filepath.Join(root, "bundle")); !os.IsNotExist(err) {
		t.Fatalf("preview wrote destination: %v", err)
	}
	result, err := ExportCurrentOKF(ctx, gateway, "alpha", root, "bundle", nil, false)
	if err != nil || len(result.Items) != 2 {
		t.Fatalf("export %+v %v", result, err)
	}
	if _, err = os.Stat(filepath.Join(root, "bundle", "log.md")); !os.IsNotExist(err) {
		t.Fatalf("history exported: %v", err)
	}
	for _, item := range result.Items {
		raw, e := os.ReadFile(filepath.Join(root, "bundle", filepath.FromSlash(item.Path)))
		if e != nil {
			t.Fatal(e)
		}
		if item.GatewayMemoryID == plainID {
			if !item.ProjectedPlain || item.DocumentID != plainID || !strings.Contains(string(raw), plainBody) || strings.Contains(string(raw), "revision:") {
				t.Fatalf("plain document %s item=%+v", raw, item)
			}
			concept, e := semanticParseConcept(string(raw))
			if e != nil {
				t.Fatal(e)
			}
			meta, _ := concept.fields["x-agent-memory"].(map[string]any)
			if _, found := meta["revision"]; found {
				t.Fatal("plain projection invented semantic revision")
			}
		} else if item.GatewayMemoryID == structuredID {
			if item.ProjectedPlain || string(raw) != stored {
				t.Fatalf("structured doc changed: %s", raw)
			}
		} else {
			t.Fatalf("unexpected item %+v", item)
		}
	}
	after, _ := moveTestMemory(t, store, "alpha", plainID)
	if after.ServerRevision != before.ServerRevision || after.Content != before.Content || len(after.OKF) != 0 {
		t.Fatalf("source changed: %+v", after)
	}
	if _, err = ExportCurrentOKF(ctx, gateway, "alpha", root, "bundle", nil, true); err == nil {
		t.Fatal("preview missed collision")
	}
	if _, err = ExportCurrentOKF(ctx, gateway, "alpha", root, "bundle", nil, false); err == nil {
		t.Fatal("export overwrote files")
	}
}
func TestExportCurrentOKFSelectedAndSecretRejection(t *testing.T) {
	ctx := t.Context()
	store := searchFixtureStore(t)
	gateway := &structuredFixtureTransport{store: store}
	body, typ := "ordinary note", "user"
	a, err := Push(ctx, store, "alpha", PushSource{}, []PushItem{{Content: &body, MemoryType: &typ}})
	if err != nil {
		t.Fatal(err)
	}
	id := *a.Results[0].GatewayMemoryID
	secret := "PASSWORD=fixture"
	_, err = Push(ctx, store, "alpha", PushSource{}, []PushItem{{Content: &secret, MemoryType: &typ}})
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	result, err := ExportCurrentOKF(ctx, gateway, "alpha", root, "selected", []string{id, id}, false)
	if err != nil || len(result.Items) != 1 {
		t.Fatalf("selected %+v %v", result, err)
	}
	_, err = ExportCurrentOKF(ctx, gateway, "alpha", root, "blocked", nil, false)
	if err == nil {
		t.Fatal("secret marker accepted")
	}
	if _, err = os.Stat(filepath.Join(root, "blocked")); !os.IsNotExist(err) {
		t.Fatalf("failed preflight wrote destination: %v", err)
	}
}
func TestExportStructuredRetainsDistinctEmbeddedID(t *testing.T) {
	ctx := t.Context()
	store := searchFixtureStore(t)
	gateway := &structuredFixtureTransport{store: store}
	item := importFixture("a36b4afa-be55-4436-8449-a9bb94df2372")
	gatewayID := "b36b4afa-be55-4436-8449-a9bb94df2372"
	content := item.Content
	typ := item.MemoryType
	created, err := Push(ctx, store, "alpha", PushSource{}, []PushItem{{Content: &content, MemoryType: &typ}})
	if err != nil {
		t.Fatal(err)
	}
	gatewayID = *created.Results[0].GatewayMemoryID
	rev := *created.Results[0].ServerRevision
	item.GatewayID = &gatewayID
	item.BaseRevision = &rev
	response, err := ImportCurrent(ctx, store, "alpha", ImportCurrentRequest{SourceNamespace: "fixture", SourceSHA256: strings.Repeat("a", 64), Memories: []ImportCurrentItem{item}})
	if err != nil || response.Results[0].Action != "mapped" {
		t.Fatalf("mapped %+v %v", response, err)
	}
	root := t.TempDir()
	result, err := ExportCurrentOKF(ctx, gateway, "alpha", root, "mapped", []string{gatewayID}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Items) != 1 || result.Items[0].GatewayMemoryID != gatewayID || result.Items[0].DocumentID != item.LegacyID {
		raw, _ := json.Marshal(result)
		t.Fatalf("identity receipt %s", raw)
	}
}

func TestExportPlainPinnedProjection(t *testing.T) {
	dir := os.Getenv("AMUX_OKF_EXPORT_REFERENCE_FIXTURE")
	if dir == "" {
		t.Skip("pinned export fixture not configured")
	}
	id := "a36b4afa-be55-4436-8449-a9bb94df2372"
	want, err := os.ReadFile(filepath.Join(dir, "export", "memories", id+".md"))
	if err != nil {
		t.Fatal(err)
	}
	record := storage.GatewayMemory{ID: id, ProjectIdent: GlobalScopeIdent, Content: "Fixture beta", MemoryType: "user"}
	got, err := projectPlainOKF(record)
	if err != nil {
		t.Fatal(err)
	}
	expected := strings.Replace(string(want), "  revision: 1\n", "", 1)
	if got != expected {
		t.Fatalf("plain projection differs from pinned export after removing unstored revision\ngot %q\nwant %q", got, expected)
	}
}
func TestExportRejectsEscapingDestinationSymlink(t *testing.T) {
	ctx := t.Context()
	store := searchFixtureStore(t)
	gateway := &structuredFixtureTransport{store: store}
	body, typ := "fixture", "user"
	if _, err := Push(ctx, store, "alpha", PushSource{}, []PushItem{{Content: &body, MemoryType: &typ}}); err != nil {
		t.Fatal(err)
	}
	root, outside := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	for _, dry := range []bool{true, false} {
		if _, err := ExportCurrentOKF(ctx, gateway, "alpha", root, filepath.Join("link", "bundle"), nil, dry); err == nil {
			t.Fatalf("dry=%v accepted escaping symlink", dry)
		}
	}
	if _, err := os.Stat(filepath.Join(outside, "bundle")); !os.IsNotExist(err) {
		t.Fatalf("outside destination changed: %v", err)
	}
}

func TestExportSupersededOnlyWhenExplicit(t *testing.T) {
	ctx := t.Context()
	store := searchFixtureStore(t)
	gateway := &structuredFixtureTransport{store: store}
	item := importFixture("a36b4afa-be55-4436-8449-a9bb94df2372")
	item.SnapshotJSON = strings.Replace(item.SnapshotJSON, `"superseded_by":null`, `"superseded_by":"replacement"`, 1)
	sum := sha256.Sum256([]byte(item.SnapshotJSON))
	item.SemanticHash = fmt.Sprintf("%x", sum)
	result, err := ImportCurrent(ctx, store, "alpha", ImportCurrentRequest{SourceNamespace: "fixture", SourceSHA256: strings.Repeat("a", 64), Memories: []ImportCurrentItem{item}})
	if err != nil || result.Results[0].GatewayID == nil {
		t.Fatalf("import %+v %v", result, err)
	}
	id := *result.Results[0].GatewayID
	root := t.TempDir()
	all, err := ExportCurrentOKF(ctx, gateway, "alpha", root, "all", nil, true)
	if err != nil || len(all.Items) != 0 {
		t.Fatalf("default export %+v %v", all, err)
	}
	selected, err := ExportCurrentOKF(ctx, gateway, "alpha", root, "selected", []string{id}, true)
	if err != nil || len(selected.Items) != 1 || selected.Items[0].GatewayMemoryID != id {
		t.Fatalf("selected %+v %v", selected, err)
	}
}
