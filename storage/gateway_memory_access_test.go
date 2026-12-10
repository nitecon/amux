package storage

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
)

func TestGatewayMemoryAccessIsScopedAtomicAndPersistent(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "gateway.sqlite")
	store, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if store != nil {
			_ = store.Close()
		}
	}()
	for _, project := range []string{"alpha", "beta"} {
		if err := store.InsertProject(ctx, Project{Ident: project, ChannelName: project, Kind: "adhoc"}); err != nil {
			t.Fatal(err)
		}
	}
	err = store.WithGatewayMemoryTx(ctx, func(tx *GatewayMemoryTx) error {
		for _, record := range []GatewayMemory{{ID: "old", ProjectIdent: "alpha", ServerRevision: 1, Content: "old", MemoryType: "project", ContentHash: "h1", CreatedAt: 3, UpdatedAt: 4}, {ID: "new", ProjectIdent: "alpha", ServerRevision: 2, Content: "new", MemoryType: "project", ContentHash: "h2", CreatedAt: 3, UpdatedAt: 5}, {ID: "other", ProjectIdent: "beta", ServerRevision: 1, Content: "other", MemoryType: "project", ContentHash: "h3", CreatedAt: 3, UpdatedAt: 6}} {
			if err := tx.InsertMemory(ctx, record); err != nil {
				return err
			}
		}
		return tx.InitializeMemoryAccess(ctx, "alpha", "new", false)
	})
	if err != nil {
		t.Fatal(err)
	}
	check := func(project, id string, want int64, known, found bool) {
		t.Helper()
		err := store.WithGatewayMemoryTx(ctx, func(tx *GatewayMemoryTx) error {
			got, ok, err := tx.MemoryAccess(ctx, project, id)
			if err == nil && (ok != found || got.Count != want || got.BaselineKnown != known) {
				t.Errorf("%s/%s access %+v found %v", project, id, got, ok)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	check("alpha", "old", 0, false, true)
	check("alpha", "new", 0, false, true)
	check("beta", "old", 0, false, false)
	rollback := errors.New("rollback")
	err = store.WithGatewayMemoryTx(ctx, func(tx *GatewayMemoryTx) error {
		if _, err := tx.IncrementMemoryAccess(ctx, "alpha", "old"); err != nil {
			return err
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	check("alpha", "old", 0, false, true)
	var wg sync.WaitGroup
	errorsCh := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errorsCh <- store.WithGatewayMemoryTx(ctx, func(tx *GatewayMemoryTx) error {
				ok, err := tx.IncrementMemoryAccess(ctx, "alpha", "old")
				if err == nil && !ok {
					return errors.New("missing scoped record")
				}
				return err
			})
		}()
	}
	wg.Wait()
	close(errorsCh)
	for err := range errorsCh {
		if err != nil {
			t.Fatal(err)
		}
	}
	err = store.WithGatewayMemoryTx(ctx, func(tx *GatewayMemoryTx) error {
		ok, err := tx.IncrementMemoryAccess(ctx, "beta", "old")
		if err == nil && ok {
			t.Error("cross-project increment")
		}
		if err != nil {
			return err
		}
		return tx.InitializeMemoryAccess(ctx, "alpha", "old", true)
	})
	if err != nil {
		t.Fatal(err)
	}
	check("alpha", "old", 8, false, true)
	err = store.WithGatewayMemoryTx(ctx, func(tx *GatewayMemoryTx) error {
		record, ok, err := tx.Memory(ctx, "alpha", "old")
		if err != nil {
			return err
		}
		if !ok || record.ServerRevision != 1 || record.UpdatedAt != 4 || record.Content != "old" {
			t.Errorf("canonical record changed: %+v", record)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Close(); err != nil {
		t.Fatal(err)
	}
	store = nil
	store, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	check("alpha", "old", 8, false, true)
	err = store.WithGatewayMemoryTx(ctx, func(tx *GatewayMemoryTx) error {
		record, _, err := tx.Memory(ctx, "alpha", "old")
		if err != nil {
			return err
		}
		timestamp := int64(10)
		record.TombstonedAt = &timestamp
		return tx.UpdateMemoryState(ctx, record)
	})
	if err != nil {
		t.Fatal(err)
	}
	check("alpha", "old", 0, false, false)
	err = store.WithGatewayMemoryTx(ctx, func(tx *GatewayMemoryTx) error {
		ok, err := tx.IncrementMemoryAccess(ctx, "alpha", "old")
		if err == nil && ok {
			t.Error("tombstone incremented")
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestGatewayMemoryAccessMigrationPreservesUnknownBaseline(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "old.sqlite")
	old, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if err = old.InsertProject(ctx, Project{Ident: "p", ChannelName: "p", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	err = old.WithGatewayMemoryTx(ctx, func(tx *GatewayMemoryTx) error {
		return tx.InsertMemory(ctx, GatewayMemory{ID: "historic", ProjectIdent: "p", ServerRevision: 1, Content: "historic", MemoryType: "project", ContentHash: "hash", CreatedAt: 1, UpdatedAt: 2})
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = old.db.ExecContext(ctx, `DROP TABLE gateway_memory_access`); err != nil {
		t.Fatal(err)
	}
	if _, err = old.db.ExecContext(ctx, `DELETE FROM amux_go_migrations WHERE version=?`, gatewayMemoryAccessMigration); err != nil {
		t.Fatal(err)
	}
	if err = old.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	if err = upgraded.WithGatewayMemoryTx(ctx, func(tx *GatewayMemoryTx) error {
		value, found, err := tx.MemoryAccess(ctx, "p", "historic")
		if err != nil {
			return err
		}
		if !found || value.Count != 0 || value.BaselineKnown {
			t.Errorf("legacy baseline=%+v found=%v", value, found)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
