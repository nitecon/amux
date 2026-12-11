package memory

import (
	"fmt"
	"testing"

	"github.com/nitecon/amux/storage"
)

func TestExplicitDeletePhysicallyPurgesMarkedMemory(t *testing.T) {
	ctx := t.Context()
	store := searchFixtureStore(t)
	source := PushSource{ClientID: strPtr("fixture-client")}
	body, typ, local := "retained body", "user", "fixture-local"
	created, err := Push(ctx, store, "alpha", source, []PushItem{{Content: &body, MemoryType: &typ, LocalMemoryID: &local}})
	if err != nil || created.Results[0].GatewayMemoryID == nil {
		t.Fatalf("create=%+v err=%v", created, err)
	}
	id, base := *created.Results[0].GatewayMemoryID, *created.Results[0].ServerRevision
	if err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		indexed, err := tx.ReplaceMemorySearch(ctx, "alpha", storage.GatewayMemorySearchDocument{MemoryID: id, ServerRevision: base, ProjectionVersion: 1, ModelIdentity: "fixture", Dimension: 1, Vector: []byte{1}}, []storage.GatewayMemorySearchSegment{{Ordinal: 0, Searchable: "fixtureterm"}})
		if err != nil || !indexed {
			return fmt.Errorf("index=%v err=%v", indexed, err)
		}
		if _, err := tx.IncrementMemoryAccess(ctx, "alpha", id); err != nil {
			return err
		}
		row, found, err := tx.Memory(ctx, "alpha", id)
		if err != nil || !found {
			return fmt.Errorf("seed found=%v err=%v", found, err)
		}
		marked := int64(100)
		row.TombstonedAt = &marked
		return tx.UpdateMemoryState(ctx, row)
	}); err != nil {
		t.Fatal(err)
	}
	stale := base - 1
	item := PushItem{GatewayMemoryID: &id, LocalMemoryID: &local, BaseRevision: &stale, Deleted: true}
	result, err := Push(ctx, store, "alpha", source, []PushItem{item})
	if err != nil || result.Results[0].Action != "conflict" || result.ServerRevision != base {
		t.Fatalf("stale=%+v err=%v", result, err)
	}
	if err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		row, found, err := tx.Memory(ctx, "alpha", id)
		if err != nil || !found || row.TombstonedAt == nil || row.Content != body {
			return fmt.Errorf("stale altered row=%+v found=%v err=%v", row, found, err)
		}
		link, err := tx.LinkedMemoryID(ctx, "alpha", *source.ClientID, local)
		if err != nil || link != id {
			return fmt.Errorf("stale altered link=%q err=%v", link, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	item.BaseRevision = &base
	result, err = Push(ctx, store, "alpha", source, []PushItem{item})
	if err != nil || result.Results[0].Action != "tombstoned" || result.ServerRevision != base+1 {
		t.Fatalf("delete=%+v err=%v", result, err)
	}
	if err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		_, found, err := tx.Memory(ctx, "alpha", id)
		if err != nil || found {
			return fmt.Errorf("row remains found=%v err=%v", found, err)
		}
		link, err := tx.LinkedMemoryID(ctx, "alpha", *source.ClientID, local)
		if err != nil || link != "" {
			return fmt.Errorf("link remains=%q err=%v", link, err)
		}
		_, found, err = tx.MemoryAccess(ctx, "alpha", id)
		if err != nil || found {
			return fmt.Errorf("access remains found=%v err=%v", found, err)
		}
		hits, err := tx.SearchLexical(ctx, []string{"alpha"}, "fixtureterm", 1, "fixture", 10)
		if err != nil || len(hits) != 0 {
			return fmt.Errorf("search remains hits=%v err=%v", hits, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	retry, err := Push(ctx, store, "alpha", source, []PushItem{item})
	if err != nil || retry.Results[0].Action != "tombstoned" || retry.ServerRevision != base+1 {
		t.Fatalf("retry=%+v err=%v", retry, err)
	}
	if err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		clock, err := tx.Revision(ctx, "alpha")
		if err != nil || clock != base+1 {
			return fmt.Errorf("retry changed clock=%d err=%v", clock, err)
		}
		link, err := tx.LinkedMemoryID(ctx, "alpha", *source.ClientID, local)
		if err != nil || link != "" {
			return fmt.Errorf("retry created link=%q err=%v", link, err)
		}
		// Reuse the ID only inside this disposable fixture: orphaned search data
		// would otherwise become visible again when its foreign key matches.
		record := storage.GatewayMemory{ID: id, ProjectIdent: "alpha", ServerRevision: base + 2, Content: "fresh", MemoryType: "user", Tags: []string{}, ContentHash: memoryHash("fresh")}
		if err := tx.InsertMemory(ctx, record); err != nil {
			return err
		}
		access, found, err := tx.MemoryAccess(ctx, "alpha", id)
		if err != nil || !found || access.Count != 0 || access.BaselineKnown {
			return fmt.Errorf("orphaned access=%+v found=%v err=%v", access, found, err)
		}
		rows, err := tx.SearchCorpus(ctx, []string{"alpha"}, "", 10)
		if err != nil || len(rows) != 1 || rows[0].Document != nil {
			return fmt.Errorf("orphaned search document=%+v err=%v", rows, err)
		}
		hits, err := tx.SearchLexical(ctx, []string{"alpha"}, "fixtureterm", 1, "fixture", 10)
		if err != nil || len(hits) != 0 {
			return fmt.Errorf("orphaned search terms=%v err=%v", hits, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
