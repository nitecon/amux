package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nitecon/amux/storage"
)

type okfImportFixtureTransport struct {
	*structuredFixtureTransport
	writes int
	failAt int
}

type changingOKFImportTransport struct {
	*okfImportFixtureTransport
	pulls  int
	change int
	id     string
}

func (g *changingOKFImportTransport) PullMemories(ctx context.Context, project string, request PullRequest) (*PullResponse, error) {
	g.pulls++
	if g.pulls == g.change {
		err := g.store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
			record, found, err := tx.Memory(ctx, project, g.id)
			if err != nil {
				return err
			}
			if !found {
				return errors.New("fixture record missing")
			}
			record.ServerRevision, err = nextGatewayMemoryRevision(ctx, tx, project)
			if err != nil {
				return err
			}
			record.UpdatedAt++
			return tx.UpdateMemory(ctx, record)
		})
		if err != nil {
			return nil, err
		}
	}
	return g.structuredFixtureTransport.PullMemories(ctx, project, request)
}

func TestImportStructuredRejectsChangedCapturedGatewayRevision(t *testing.T) {
	for _, change := range []int{2, 3} {
		t.Run(fmt.Sprintf("pull_%d", change), func(t *testing.T) {
			ctx := t.Context()
			base, _, record := structuredFixture(t)
			fixture := &okfImportFixtureTransport{structuredFixtureTransport: base}
			root := t.TempDir()
			if _, err := ExportCurrentOKF(ctx, fixture, "alpha", root, "bundle", nil, false); err != nil {
				t.Fatal(err)
			}
			gateway := &changingOKFImportTransport{okfImportFixtureTransport: fixture, change: change, id: record.ID}
			result, err := ImportCurrentOKF(ctx, gateway, "alpha", OKFImportOptions{Root: root, Source: "bundle", Apply: true})
			if !errors.Is(err, ErrRecordConflict) || base.writes != 0 {
				t.Fatalf("changed captured revision accepted: result=%+v writes=%d err=%v", result, base.writes, err)
			}
			current, err := CurrentRecord(ctx, base, "alpha", record.ID)
			if err != nil || current.ServerRevision <= record.ServerRevision || current.Content != record.Content {
				t.Fatalf("concurrent metadata update lost: record=%+v err=%v", current, err)
			}
		})
	}
}

func (g *okfImportFixtureTransport) CreateMemoryOKF(ctx context.Context, project string, request OKFCreateRequest) (*OKFCreateResult, error) {
	if !request.DryRun {
		g.writes++
		if g.failAt > 0 && g.writes == g.failAt {
			return nil, errors.New("fixture lost acknowledgement")
		}
	}
	return CreateOrBootstrapOKF(ctx, g.store, project, request)
}
func TestImportCurrentOKFPlainReceiptAndStaleCAS(t *testing.T) {
	ctx := t.Context()
	store := searchFixtureStore(t)
	gateway := &okfImportFixtureTransport{structuredFixtureTransport: &structuredFixtureTransport{store: store}}
	body, typ := "original plain", "user"
	created, err := Push(ctx, store, "alpha", PushSource{}, []PushItem{{Content: &body, MemoryType: &typ}})
	if err != nil {
		t.Fatal(err)
	}
	id := *created.Results[0].GatewayMemoryID
	root := t.TempDir()
	receipt, err := ExportCurrentOKF(ctx, gateway, "alpha", root, "bundle", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	bases, err := ReadOKFImportBaselines(ctx, strings.NewReader(string(raw)), "alpha")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "bundle", "memories", id+".md")
	document, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	document = []byte(strings.Replace(string(document), "\n---\n"+body, "\n---\nedited plain", 1))
	if err = os.WriteFile(path, document, 0600); err != nil {
		t.Fatal(err)
	}
	options := OKFImportOptions{Root: root, Source: "bundle", Baselines: bases}
	preview, err := ImportCurrentOKF(ctx, gateway, "alpha", options)
	if err != nil || !preview.DryRun || len(preview.Items) != 1 || gateway.writes != 0 {
		t.Fatalf("preview %+v %v", preview, err)
	}
	options.Apply = true
	applied, err := ImportCurrentOKF(ctx, gateway, "alpha", options)
	if err != nil || applied.Items[0].Action != "updated" {
		t.Fatalf("apply %+v %v", applied, err)
	}
	record, _ := moveTestMemory(t, store, "alpha", id)
	if record.Content != "edited plain" || len(record.OKF) == 0 {
		t.Fatalf("record %+v", record)
	}
	if _, err = ImportCurrentOKF(ctx, gateway, "alpha", options); err == nil {
		t.Fatal("stale original baseline accepted")
	}
}
func TestImportCurrentOKFStructuredMappedSourceAndFreshIDs(t *testing.T) {
	ctx := t.Context()
	store := searchFixtureStore(t)
	gateway := &okfImportFixtureTransport{structuredFixtureTransport: &structuredFixtureTransport{store: store}}
	item := importFixture("a36b4afa-be55-4436-8449-a9bb94df2372")
	content, typ := item.Content, item.MemoryType
	created, err := Push(ctx, store, "alpha", PushSource{}, []PushItem{{Content: &content, MemoryType: &typ}})
	if err != nil {
		t.Fatal(err)
	}
	id, revision := *created.Results[0].GatewayMemoryID, *created.Results[0].ServerRevision
	item.GatewayID = &id
	item.BaseRevision = &revision
	response, err := ImportCurrent(ctx, store, "alpha", ImportCurrentRequest{SourceNamespace: "fixture", SourceSHA256: strings.Repeat("a", 64), Memories: []ImportCurrentItem{item}})
	if err != nil || response.Results[0].Action != "mapped" {
		t.Fatalf("map %+v %v", response, err)
	}
	root := t.TempDir()
	if _, err = ExportCurrentOKF(ctx, gateway, "alpha", root, "bundle", nil, false); err != nil {
		t.Fatal(err)
	}
	options := OKFImportOptions{Root: root, Source: "bundle"}
	preview, err := ImportCurrentOKF(ctx, gateway, "alpha", options)
	if err != nil || len(preview.Items) != 1 || preview.Items[0].SourceID != item.LegacyID || preview.Items[0].GatewayMemoryID != id {
		t.Fatalf("mapped preview %+v %v", preview, err)
	}
	options.Apply = true
	applied, err := ImportCurrentOKF(ctx, gateway, "alpha", options)
	if err != nil || applied.Items[0].Action != "unchanged" {
		t.Fatalf("mapped no-op %+v %v", applied, err)
	}
	options.NewIDs = true
	fresh, err := ImportCurrentOKF(ctx, gateway, "alpha", options)
	if err != nil || fresh.Items[0].Action != "created" || fresh.Items[0].GatewayMemoryID == id || fresh.Items[0].SourceID != item.LegacyID {
		t.Fatalf("fresh %+v %v", fresh, err)
	}
	record, found := moveTestMemory(t, store, "alpha", fresh.Items[0].GatewayMemoryID)
	if !found || record.Content != content {
		t.Fatalf("fresh record %+v", record)
	}
}
func TestImportCurrentOKFPreflightAndPartialReceipts(t *testing.T) {
	ctx := t.Context()
	store := searchFixtureStore(t)
	gateway := &okfImportFixtureTransport{structuredFixtureTransport: &structuredFixtureTransport{store: store}, failAt: 2}
	root := t.TempDir()
	dir := filepath.Join(root, "bundle", "memories")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"one.md", "two.md"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("---\ntype: Decision\n---\n"+name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	options := OKFImportOptions{Root: root, Source: "bundle", NewIDs: true, Apply: true}
	result, err := ImportCurrentOKF(ctx, gateway, "alpha", options)
	if err == nil || len(result.Items) != 2 || result.Items[0].Action != "created" || result.Items[0].GatewayMemoryID == "" || result.Items[1].Action != "failed_or_uncertain" {
		t.Fatalf("partial %+v %v", result, err)
	}
	if err = os.WriteFile(filepath.Join(dir, "two.md"), []byte("not OKF"), 0600); err != nil {
		t.Fatal(err)
	}
	gateway.writes = 0
	if _, err = ImportCurrentOKF(ctx, gateway, "alpha", options); err == nil || gateway.writes != 0 {
		t.Fatalf("invalid second file wrote first: writes=%d err=%v", gateway.writes, err)
	}
}
func TestImportBaselineValidation(t *testing.T) {
	id := "a36b4afa-be55-4436-8449-a9bb94df2372"
	valid := fmt.Sprintf(`{%q:4}`, id)
	m, err := ReadOKFImportBaselines(t.Context(), strings.NewReader(valid), "alpha")
	if err != nil || m[id] != 4 {
		t.Fatalf("map=%v err=%v", m, err)
	}
	bad := fmt.Sprintf(`{%q:4,%q:5}`, id, id)
	if _, err = ReadOKFImportBaselines(t.Context(), strings.NewReader(bad), "alpha"); err == nil {
		t.Fatal("duplicate baseline accepted")
	}
}

func TestImportNewIDsPreservesOpaqueReferences(t *testing.T) {
	ctx := t.Context()
	store := searchFixtureStore(t)
	gateway := &okfImportFixtureTransport{structuredFixtureTransport: &structuredFixtureTransport{store: store}}
	root := t.TempDir()
	doc := "---\ntype: Decision\nx-agent-memory:\n  id: a36b4afa-be55-4436-8449-a9bb94df2372\n  revision: 4\n  project: alpha\n  scope: project\n  edges:\n  - target: memory://project/foreign/opaque\n    relation: derived_from\ncustom: {n: 9007199254740993}\n---\nnew record\n"
	if err := os.WriteFile(filepath.Join(root, "one.md"), []byte(doc), 0600); err != nil {
		t.Fatal(err)
	}
	result, err := ImportCurrentOKF(ctx, gateway, "alpha", OKFImportOptions{Root: root, Source: "one.md", NewIDs: true, Apply: true})
	if err != nil || len(result.Items) != 1 || result.Items[0].Action != "created" || result.Items[0].SourceID != "a36b4afa-be55-4436-8449-a9bb94df2372" {
		t.Fatalf("result %+v %v", result, err)
	}
	id := result.Items[0].GatewayMemoryID
	rendered, err := CurrentOKFDocument(ctx, gateway, "alpha", id)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rendered, "memory://project/foreign/opaque") || !strings.Contains(rendered, "9007199254740993") {
		t.Fatalf("metadata or opaque reference changed: %s", rendered)
	}
}
func TestImportRejectsMissingIDsAndSymlinkBeforeWrites(t *testing.T) {
	ctx := t.Context()
	store := searchFixtureStore(t)
	gateway := &okfImportFixtureTransport{structuredFixtureTransport: &structuredFixtureTransport{store: store}}
	root := t.TempDir()
	id := "a36b4afa-be55-4436-8449-a9bb94df2372"
	document := "---\ntype: Decision\n---\nbody"
	if err := os.WriteFile(filepath.Join(root, id+".md"), []byte(document), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ImportCurrentOKF(ctx, gateway, "alpha", OKFImportOptions{Root: root, Source: id + ".md", Apply: true}); err == nil || gateway.writes != 0 {
		t.Fatalf("unknown ID accepted: writes=%d err=%v", gateway.writes, err)
	}
	if err := os.Symlink(id+".md", filepath.Join(root, "alias.md")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if _, err := ImportCurrentOKF(ctx, gateway, "alpha", OKFImportOptions{Root: root, Source: "alias.md", NewIDs: true, Apply: true}); err == nil || gateway.writes != 0 {
		t.Fatalf("symlink accepted: writes=%d err=%v", gateway.writes, err)
	}
}

func TestImportNewIDMatchesPinnedSnapshotExceptIdentity(t *testing.T) {
	dir := os.Getenv("AMUX_OKF_IMPORT_REFERENCE_FIXTURE")
	if dir == "" {
		t.Skip("pinned physical import fixture not configured")
	}
	store := searchFixtureStore(t)
	gateway := &okfImportFixtureTransport{structuredFixtureTransport: &structuredFixtureTransport{store: store}}
	result, err := ImportCurrentOKF(t.Context(), gateway, "alpha", OKFImportOptions{Root: dir, Source: "bundle", NewIDs: true, Apply: true})
	if err != nil || len(result.Items) != 1 {
		t.Fatalf("import %+v %v", result, err)
	}
	record, found := moveTestMemory(t, store, "alpha", result.Items[0].GatewayMemoryID)
	if !found {
		t.Fatal("imported record missing")
	}
	var root map[string]json.RawMessage
	var state currentSnapshot
	if json.Unmarshal(gatewayMemoryProvenance(record.Provenance), &root) != nil || json.Unmarshal(root[currentSnapshotKey], &state) != nil {
		t.Fatal("snapshot receipt missing")
	}
	raw, err := os.ReadFile(filepath.Join(dir, "snapshot.json"))
	if err != nil {
		t.Fatal(err)
	}
	expected := strings.TrimSpace(string(raw))
	expected = strings.ReplaceAll(expected, "a36b4afa-be55-4436-8449-a9bb94df2373", record.ID)
	if state.SnapshotJSON != expected {
		t.Fatalf("native snapshot differs from pinned after identity substitution\ngot:  %s\nwant: %s", state.SnapshotJSON, expected)
	}
}
