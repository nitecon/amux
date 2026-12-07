package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nitecon/amux/storage"
)

func TestMoveScopePagedPreviewApplyAndFence(t *testing.T) {
	ctx := t.Context()
	store := searchFixtureStore(t)
	if err := store.InsertProject(ctx, storage.Project{Ident: "beta", ChannelName: "beta", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	if err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		for i := 1; i <= 257; i++ {
			id := fmt.Sprintf("%08x-0000-4000-8000-000000000000", i)
			content := fmt.Sprintf("content %d", i)
			if err := tx.InsertMemory(ctx, storage.GatewayMemory{ID: id, ProjectIdent: "alpha", ServerRevision: int64(i), Content: content, MemoryType: "user", ContentHash: memoryHash(content), CreatedAt: 1, UpdatedAt: 1}); err != nil {
				return err
			}
		}
		id := "00000001-0000-4000-8000-000000000000"
		if err := tx.InitializeMemoryAccess(ctx, "alpha", id, true); err != nil {
			return err
		}
		if _, err := tx.IncrementMemoryAccess(ctx, "alpha", id); err != nil {
			return err
		}
		return tx.SaveLink(ctx, "alpha", "fixture", "local", id, 1)
	}); err != nil {
		t.Fatal(err)
	}
	req := MoveScopeRequest{TargetProject: "beta", BaseRevision: 257}
	preview, err := MoveScope(ctx, store, "alpha", req)
	if err != nil || !preview.DryRun || preview.Count != 257 || preview.SourceRevision != 257 {
		t.Fatalf("preview=%+v err=%v", preview, err)
	}
	if _, found := moveTestMemory(t, store, "alpha", preview.Items[0].GatewayMemoryID); !found {
		t.Fatal("preview moved row")
	}
	req.Apply = true
	result, err := MoveScope(ctx, store, "alpha", req)
	if err != nil || result.DryRun || result.Count != 257 || result.SourceRevision != 514 {
		t.Fatalf("apply=%+v err=%v", result, err)
	}
	for i, item := range result.Items {
		if item.GatewayMemoryID != preview.Items[i].GatewayMemoryID || item.ServerRevision != int64(i+1) {
			t.Fatalf("item %d: %+v", i, item)
		}
	}
	if _, err := MoveScope(ctx, store, "alpha", req); !errors.Is(err, ErrRecordConflict) {
		t.Fatalf("stale retry=%v", err)
	}
	if err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		id := result.Items[0].GatewayMemoryID
		access, found, err := tx.MemoryAccess(ctx, "beta", id)
		if err != nil || !found || access.Count != 1 {
			return fmt.Errorf("access=%+v found=%v err=%v", access, found, err)
		}
		link, err := tx.LinkedMemoryID(ctx, "alpha", "fixture", "local")
		if err != nil || link != "" {
			return fmt.Errorf("link=%q err=%v", link, err)
		}
		rows, err := tx.SearchCorpus(ctx, []string{"beta"}, "", 1)
		if err != nil || len(rows) != 1 || rows[0].Document != nil {
			return fmt.Errorf("rows=%v err=%v", rows, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestMoveScopeRollbackAndEmptySameScope(t *testing.T) {
	ctx := t.Context()
	store, err := storage.Open(ctx, t.TempDir()+"/scope.sqlite")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err = store.InsertProject(ctx, storage.Project{Ident: "alpha", ChannelName: "alpha", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	empty, err := MoveScope(ctx, store, "alpha", MoveScopeRequest{TargetProject: GlobalScopeIdent})
	if err != nil || empty.Count != 0 || empty.SourceRevision != 0 {
		t.Fatalf("empty=%+v %v", empty, err)
	}
	if err = store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		for i := 1; i <= 2; i++ {
			typ := "user"
			if i == 2 {
				typ = "invalid-type"
			}
			id := fmt.Sprintf("%08x-0000-4000-8000-000000000000", i)
			if err := tx.InsertMemory(ctx, storage.GatewayMemory{ID: id, ProjectIdent: "alpha", ServerRevision: int64(i), Content: "x", MemoryType: typ, ContentHash: memoryHash("x"), CreatedAt: 1, UpdatedAt: 1}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	same, err := MoveScope(ctx, store, "alpha", MoveScopeRequest{TargetProject: "alpha", BaseRevision: 2, Apply: true})
	if err != nil || same.Count != 2 || same.SourceRevision != 2 {
		t.Fatalf("same=%+v err=%v", same, err)
	}
	for _, apply := range []bool{false, true} {
		_, err = MoveScope(ctx, store, "alpha", MoveScopeRequest{TargetProject: GlobalScopeIdent, BaseRevision: 2, Apply: apply})
		if err == nil {
			t.Fatal("invalid late row accepted")
		}
	}
	if err = store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		exists, e := tx.ProjectExists(ctx, GlobalScopeIdent)
		if e != nil || exists {
			return fmt.Errorf("global exists=%v err=%v", exists, e)
		}
		clock, e := tx.Revision(ctx, "alpha")
		if e != nil || clock != 2 {
			return fmt.Errorf("clock=%d err=%v", clock, e)
		}
		rows, e := tx.SearchCorpus(ctx, []string{"alpha"}, "", 10)
		if e != nil || len(rows) != 2 {
			return fmt.Errorf("rows=%d err=%v", len(rows), e)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err = MoveScope(context.Background(), store, "alpha", MoveScopeRequest{TargetProject: "alpha", BaseRevision: 1}); !errors.Is(err, ErrRecordConflict) {
		t.Fatalf("stale=%v", err)
	}
}

func TestMoveScopeIncludesSupersededCurrentRow(t *testing.T) {
	store := searchFixtureStore(t)
	ctx := t.Context()
	if err := store.InsertProject(ctx, storage.Project{Ident: "beta", ChannelName: "beta", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	item := importFixture("a36b4afa-be55-4436-8449-a9bb94df2372")
	item.SnapshotJSON = ""
	item.SemanticHash = ""
	item.SourceRevision = 0
	item.SourceMetadata = json.RawMessage(`{"superseded_by":"replacement"}`)
	created, err := ImportCurrent(ctx, store, "alpha", ImportCurrentRequest{SourceNamespace: "plain", SourceSHA256: strings.Repeat("b", 64), Memories: []ImportCurrentItem{item}})
	if err != nil || created.Results[0].Action != "created" {
		t.Fatalf("import=%+v %v", created, err)
	}
	id := *created.Results[0].GatewayID
	base := *created.Results[0].ServerRevision
	preview, err := MoveScope(ctx, store, "alpha", MoveScopeRequest{TargetProject: "beta", BaseRevision: base})
	if err != nil || preview.Count != 1 || preview.Items[0].GatewayMemoryID != id {
		t.Fatalf("preview=%+v %v", preview, err)
	}
	_, err = MoveScope(ctx, store, "alpha", MoveScopeRequest{TargetProject: "beta", BaseRevision: base, Apply: true})
	if err != nil {
		t.Fatal(err)
	}
	record, found := moveTestMemory(t, store, "beta", id)
	if !found {
		t.Fatal("missing moved record")
	}
	hidden, err := importedSuperseded(record)
	if err != nil || !hidden {
		t.Fatalf("superseded=%v %v", hidden, err)
	}
}
