package memory

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/nitecon/amux/storage"
)

func TestRecordAccessCountsUniqueScopedResults(t *testing.T) {
	ctx := context.Background()
	store, err := openMemoryFixture(ctx, filepath.Join(t.TempDir(), "gateway.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for _, p := range []string{"alpha", "beta"} {
		if err := store.InsertProject(ctx, storage.Project{Ident: p, ChannelName: p, Kind: "adhoc"}); err != nil {
			t.Fatal(err)
		}
	}
	err = store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		for _, r := range []storage.GatewayMemory{{ID: "first", ProjectIdent: "alpha", ServerRevision: 1, Content: "a", MemoryType: "project", ContentHash: "a", CreatedAt: 1, UpdatedAt: 2}, {ID: "second", ProjectIdent: "beta", ServerRevision: 1, Content: "b", MemoryType: "project", ContentHash: "b", CreatedAt: 1, UpdatedAt: 3}} {
			if err := tx.InsertMemory(ctx, r); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	refs := []AccessRef{{Project: "alpha", ID: "first"}, {Project: "alpha", ID: "first"}, {Project: "beta", ID: "second"}, {Project: "beta", ID: "first"}}
	if err := RecordAccess(ctx, store, refs); err != nil {
		t.Fatal(err)
	}
	if err := RecordAccess(ctx, store, []AccessRef{{Project: "alpha", ID: "first"}}); err != nil {
		t.Fatal(err)
	}
	err = store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		for _, tc := range []struct {
			p, id string
			count int64
		}{{"alpha", "first", 2}, {"beta", "second", 1}} {
			got, ok, err := tx.MemoryAccess(ctx, tc.p, tc.id)
			if err != nil {
				return err
			}
			if !ok || got.Count != tc.count || got.BaselineKnown {
				t.Errorf("access %s/%s=%+v found=%v", tc.p, tc.id, got, ok)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestPushDoesNotInventHistoricalAccessBaseline(t *testing.T) {
	ctx := context.Background()
	store, err := openMemoryFixture(ctx, filepath.Join(t.TempDir(), "gateway.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.InsertProject(ctx, storage.Project{Ident: "p", ChannelName: "p", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	content, localID, clientID, memoryType := "previously used memory", "legacy-id", "legacy-client", "project"
	response, err := Push(ctx, store, "p", PushSource{ClientID: &clientID}, []PushItem{{LocalMemoryID: &localID, Content: &content, MemoryType: &memoryType}})
	if err != nil || response == nil || len(response.Results) != 1 || response.Results[0].GatewayMemoryID == nil {
		t.Fatalf("push=%+v err=%v", response, err)
	}
	id := *response.Results[0].GatewayMemoryID
	err = store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		value, found, err := tx.MemoryAccess(ctx, "p", id)
		if err != nil {
			return err
		}
		if !found || value.Count != 0 || value.BaselineKnown {
			t.Errorf("pushed baseline=%+v found=%v", value, found)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
