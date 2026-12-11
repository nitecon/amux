package memory

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/storage"
)

func TestPrunePhysicalDeleteUsesKnownAggregateAndCurrentAge(t *testing.T) {
	ctx := t.Context()
	store := searchFixtureStore(t)
	old := gatewayMemoryNow() - int64(100*24*time.Hour/time.Millisecond)
	insert := func(updated int64, known bool) string {
		t.Helper()
		id := uuid.NewString()
		if err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
			revision, err := nextGatewayMemoryRevision(ctx, tx, "alpha")
			if err != nil {
				return err
			}
			if err = tx.InsertMemory(ctx, storage.GatewayMemory{ID: id, ProjectIdent: "alpha", ServerRevision: revision, Content: "durable why and how", MemoryType: "user", CreatedAt: old, UpdatedAt: updated}); err != nil {
				return err
			}
			return tx.InitializeMemoryAccess(ctx, "alpha", id, known)
		}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	eligible := insert(old, true)
	used := insert(old, true)
	unknown := insert(old, false)
	recent := insert(gatewayMemoryNow(), true)
	if err := RecordAccess(ctx, store, []AccessRef{{Project: "alpha", ID: used}}); err != nil {
		t.Fatal(err)
	}
	preview, err := Prune(ctx, store, "alpha", PruneRequest{OlderThanDays: 90})
	if err != nil || !preview.DryRun || len(preview.Items) != 1 || preview.Items[0].ID != eligible {
		t.Fatalf("preview=%+v error=%v", preview, err)
	}
	if _, found := moveTestMemory(t, store, "alpha", eligible); !found {
		t.Fatal("preview deleted record")
	}
	// Access does not change a content revision. Apply must check the current
	// aggregate again rather than trusting the earlier preview's count.
	if err = RecordAccess(ctx, store, []AccessRef{{Project: "alpha", ID: eligible}}); err != nil {
		t.Fatal(err)
	}
	applied, err := Prune(ctx, store, "alpha", PruneRequest{OlderThanDays: 90, Apply: true})
	if err != nil || len(applied.Items) != 0 {
		t.Fatalf("access after preview ignored: %+v %v", applied, err)
	}
	applied, err = Prune(ctx, store, "alpha", PruneRequest{OlderThanDays: 90, MaxAccessCount: 1, Apply: true})
	if err != nil || applied.DryRun || len(applied.Items) != 2 {
		t.Fatalf("apply=%+v error=%v", applied, err)
	}
	for _, id := range []string{eligible, used} {
		if _, found := moveTestMemory(t, store, "alpha", id); found {
			t.Fatal("pruned record retained")
		}
		if err = store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
			_, found, err := tx.MemoryAccess(ctx, "alpha", id)
			if found {
				t.Error("deleted access retained")
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{unknown, recent} {
		if _, found := moveTestMemory(t, store, "alpha", id); !found {
			t.Fatal("protected record deleted")
		}
	}
	if _, err = Prune(ctx, store, "alpha", PruneRequest{OlderThanDays: -1}); !errors.Is(err, ErrPruneRequest) {
		t.Fatalf("invalid request: %v", err)
	}
}

func TestPruneRollsBackAllDeletesOnInvalidCurrentSnapshot(t *testing.T) {
	ctx := t.Context()
	store := searchFixtureStore(t)
	ids := []string{"00000000-0000-4000-8000-000000000001", "00000000-0000-4000-8000-000000000002"}
	old := gatewayMemoryNow() - int64(100*24*time.Hour/time.Millisecond)
	if err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		for i, id := range ids {
			record := storage.GatewayMemory{ID: id, ProjectIdent: "alpha", ServerRevision: int64(i + 1), Content: "retained explanation", MemoryType: "user", CreatedAt: old, UpdatedAt: old}
			if i == 1 {
				raw, _ := json.Marshal(map[string]any{currentSnapshotKey: map[string]any{"kind": "legacy-snapshot-v1"}})
				record.Provenance = json.RawMessage(raw)
			}
			if err := tx.InsertMemory(ctx, record); err != nil {
				return err
			}
			if err := tx.InitializeMemoryAccess(ctx, "alpha", id, true); err != nil {
				return err
			}
		}
		return tx.FloorMemoryRevision(ctx, "alpha", 2)
	}); err != nil {
		t.Fatal(err)
	}
	if result, err := Prune(ctx, store, "alpha", PruneRequest{OlderThanDays: 90, Apply: true}); err == nil || result != nil {
		t.Fatalf("invalid snapshot accepted: %+v %v", result, err)
	}
	for _, id := range ids {
		if _, found := moveTestMemory(t, store, "alpha", id); !found {
			t.Fatal("partial deletion escaped rollback")
		}
	}
	if err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		revision, err := tx.Revision(ctx, "alpha")
		if revision != 2 {
			t.Errorf("clock advanced after rollback: %d", revision)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
