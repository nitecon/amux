package memory

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nitecon/amux/storage"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestCreateOrBootstrapOKFAtomic(t *testing.T) {
	ctx := t.Context()
	store := searchFixtureStore(t)
	document := "---\ntype: Decision\ntitle: Created\n---\nnew content\n"
	preview, err := CreateOrBootstrapOKF(ctx, store, "alpha", OKFCreateRequest{Document: document, DryRun: true})
	if err != nil || !preview.Created || !preview.DryRun || preview.GatewayMemoryID != "" || preview.ServerRevision != 0 {
		t.Fatalf("preview %+v %v", preview, err)
	}
	created, err := CreateOrBootstrapOKF(ctx, store, "alpha", OKFCreateRequest{Document: document})
	if err != nil || !created.Created || created.GatewayMemoryID == "" || created.SemanticRevision != 1 {
		t.Fatalf("create %+v %v", created, err)
	}
	record, found := moveTestMemory(t, store, "alpha", created.GatewayMemoryID)
	if !found || record.Content != "new content\n" || len(record.OKF) == 0 {
		t.Fatalf("created record %+v found=%v", record, found)
	}
	_, err = CreateOrBootstrapOKF(ctx, store, "alpha", OKFCreateRequest{Document: document, GatewayMemoryID: record.ID, BaseRevision: &record.ServerRevision})
	if !errors.Is(err, ErrDocumentUpdateNeedsOKF) {
		t.Fatalf("structured bypass %v", err)
	}
	if _, err = CreateOrBootstrapOKF(ctx, store, "alpha", OKFCreateRequest{Document: "---\ntype: Decision\nx-agent-memory:\n  id: a36b4afa-be55-4436-8449-a9bb94df2372\n---\nbody"}); !errors.Is(err, ErrOKFCreateRequest) {
		t.Fatalf("new supplied ID: %v", err)
	}
	body, typ := "old plain body", "user"
	plain, err := Push(ctx, store, "alpha", PushSource{}, []PushItem{{Content: &body, MemoryType: &typ}})
	if err != nil {
		t.Fatal(err)
	}
	id, rev := *plain.Results[0].GatewayMemoryID, *plain.Results[0].ServerRevision
	stale := rev + 1
	if _, err = CreateOrBootstrapOKF(ctx, store, "alpha", OKFCreateRequest{Document: document, GatewayMemoryID: id, BaseRevision: &stale}); !errors.Is(err, ErrRecordConflict) {
		t.Fatalf("stale %v", err)
	}
	boot, err := CreateOrBootstrapOKF(ctx, store, "alpha", OKFCreateRequest{Document: document, GatewayMemoryID: id, BaseRevision: &rev})
	if err != nil || boot.Created || boot.GatewayMemoryID != id {
		t.Fatalf("bootstrap %+v %v", boot, err)
	}
	after, found := moveTestMemory(t, store, "alpha", id)
	if !found || after.Content != "new content\n" || after.ServerRevision <= rev {
		t.Fatalf("bootstrap record %+v", after)
	}
	var root map[string]json.RawMessage
	var state currentSnapshot
	if json.Unmarshal(gatewayMemoryProvenance(after.Provenance), &root) != nil || json.Unmarshal(root[currentSnapshotKey], &state) != nil {
		t.Fatal("missing current snapshot")
	}
	snapshot, err := ParseLegacySnapshot([]byte(state.SnapshotJSON), state.SemanticHash)
	if err != nil || string(snapshot.Fields["content_raw"]) != `"old plain body"` {
		t.Fatalf("bootstrap snapshot %+v %v", snapshot, err)
	}
}
func TestCreateOKFMatchesPinnedSnapshot(t *testing.T) {
	dir := os.Getenv("AMUX_OKF_NEW_REFERENCE_FIXTURE")
	if dir == "" {
		t.Skip("pinned fixture not configured")
	}
	read := func(name string) []byte {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	store := searchFixtureStore(t)
	document := string(read("input.md"))
	result, err := CreateOrBootstrapOKF(t.Context(), store, "alpha", OKFCreateRequest{Document: document})
	if err != nil {
		t.Fatal(err)
	}
	record, found := moveTestMemory(t, store, "alpha", result.GatewayMemoryID)
	if !found {
		t.Fatal("missing record")
	}
	var root map[string]json.RawMessage
	var state currentSnapshot
	_ = json.Unmarshal(gatewayMemoryProvenance(record.Provenance), &root)
	_ = json.Unmarshal(root[currentSnapshotKey], &state)
	expected := strings.TrimSpace(string(read("snapshot.json")))
	expected = strings.ReplaceAll(expected, "8178fda6-7e1e-402b-af5b-a7bace7f8cf6", record.ID)
	if state.SnapshotJSON != expected {
		t.Fatalf("got %s\nwant %s", state.SnapshotJSON, expected)
	}
}

func TestCreateOKFPreviewAndConflictHaveNoPartialEffects(t *testing.T) {
	ctx := t.Context()
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "new.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	document := "---\ntype: Decision\n---\nfixture\n"
	preview, err := CreateOrBootstrapOKF(ctx, store, GlobalScopeIdent, OKFCreateRequest{Document: document, DryRun: true})
	if err != nil || !preview.Created || preview.GatewayMemoryID != "" || preview.ServerRevision != 0 {
		t.Fatalf("preview %+v %v", preview, err)
	}
	if err = store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		exists, e := tx.ProjectExists(ctx, GlobalScopeIdent)
		if e != nil {
			return e
		}
		if exists {
			return fmt.Errorf("preview created global scope")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	oversized := "---\ntype: Decision\n---\n" + strings.Repeat("x", OKFMaxDocumentBytes)
	if _, err = CreateOrBootstrapOKF(ctx, store, GlobalScopeIdent, OKFCreateRequest{Document: oversized}); err == nil {
		t.Fatal("oversized output accepted")
	}
	if err = store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		exists, e := tx.ProjectExists(ctx, GlobalScopeIdent)
		if e != nil {
			return e
		}
		if exists {
			return fmt.Errorf("failed document created global scope")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestBootstrapOKFPreservesOpaqueProvenance(t *testing.T) {
	ctx := t.Context()
	store := searchFixtureStore(t)
	body, typ := "plain", "user"
	original := json.RawMessage(`{"_amux_memory_current":{"kind":"custom","n":9007199254740993},"kept":true}`)
	created, err := Push(ctx, store, "alpha", PushSource{}, []PushItem{{Content: &body, MemoryType: &typ, Provenance: original}})
	if err != nil {
		t.Fatal(err)
	}
	id, rev := *created.Results[0].GatewayMemoryID, *created.Results[0].ServerRevision
	_, err = CreateOrBootstrapOKF(ctx, store, "alpha", OKFCreateRequest{Document: "---\ntype: Decision\n---\nnew body", GatewayMemoryID: id, BaseRevision: &rev})
	if err != nil {
		t.Fatal(err)
	}
	record, _ := moveTestMemory(t, store, "alpha", id)
	var root map[string]json.RawMessage
	if json.Unmarshal(gatewayMemoryProvenance(record.Provenance), &root) != nil {
		t.Fatal("invalid provenance")
	}
	var expected, got any
	decoder := json.NewDecoder(strings.NewReader(string(original)))
	decoder.UseNumber()
	_ = decoder.Decode(&expected)
	decoder = json.NewDecoder(strings.NewReader(string(root["_amux_prior_provenance"])))
	decoder.UseNumber()
	_ = decoder.Decode(&got)
	if !reflect.DeepEqual(expected, got) {
		t.Fatalf("provenance lost: %s", gatewayMemoryProvenance(record.Provenance))
	}
}

func TestConcurrentPlainOKFBootstrapCAS(t *testing.T) {
	ctx := t.Context()
	store := searchFixtureStore(t)
	body, typ := "plain", "user"
	created, err := Push(ctx, store, "alpha", PushSource{}, []PushItem{{Content: &body, MemoryType: &typ}})
	if err != nil {
		t.Fatal(err)
	}
	id, rev := *created.Results[0].GatewayMemoryID, *created.Results[0].ServerRevision
	document := "---\ntype: Decision\n---\nupdated\n"
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			_, e := CreateOrBootstrapOKF(ctx, store, "alpha", OKFCreateRequest{Document: document, GatewayMemoryID: id, BaseRevision: &rev})
			errs <- e
		}()
	}
	success, conflicts := 0, 0
	for i := 0; i < 2; i++ {
		e := <-errs
		if e == nil {
			success++
		} else if errors.Is(e, ErrRecordConflict) {
			conflicts++
		} else {
			t.Fatalf("unexpected error %v", e)
		}
	}
	if success != 1 || conflicts != 1 {
		t.Fatalf("success=%d conflicts=%d", success, conflicts)
	}
}
