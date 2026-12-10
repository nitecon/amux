package storage

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
)

func TestGatewayMemoryTransactionCRUDAndRollback(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "memory.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.InsertProject(ctx, Project{Ident: "project", ChannelName: "project", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	record := GatewayMemory{ID: "id", ProjectIdent: "project", ServerRevision: 1, Content: "content", MemoryType: "project", Tags: []string{"go"}, ContentHash: "hash", OKF: json.RawMessage(`{"version":1}`), CreatedAt: 1, UpdatedAt: 1}
	rollback := errors.New("rollback")
	err = store.WithGatewayMemoryTx(ctx, func(tx *GatewayMemoryTx) error {
		if err := tx.InsertMemory(ctx, record); err != nil {
			return err
		}
		if err := tx.SaveLink(ctx, "project", "client", "local", record.ID, 2); err != nil {
			return err
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatalf("rollback error: %v", err)
	}
	err = store.WithGatewayMemoryTx(ctx, func(tx *GatewayMemoryTx) error {
		_, exists, err := tx.Memory(ctx, "project", "id")
		if err != nil {
			return err
		}
		if exists {
			t.Error("rolled-back record remains")
		}
		id, err := tx.LinkedMemoryID(ctx, "project", "client", "local")
		if id != "" {
			t.Error("rolled-back link remains")
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	err = store.WithGatewayMemoryTx(ctx, func(tx *GatewayMemoryTx) error {
		if err := tx.InsertMemory(ctx, record); err != nil {
			return err
		}
		if err := tx.SaveLink(ctx, "project", "client", "local", record.ID, 2); err != nil {
			return err
		}
		revision, err := tx.Revision(ctx, "project")
		if err != nil {
			return err
		}
		if revision != 1 {
			t.Errorf("revision = %d", revision)
		}
		found, exists, err := tx.ActiveMemoryByHash(ctx, "project", "hash")
		if err != nil {
			return err
		}
		if !exists || found.ID != record.ID || !reflect.DeepEqual(found.Tags, record.Tags) {
			t.Errorf("found = %+v", found)
		}
		other, err := tx.LinkedMemoryID(ctx, "other", "client", "local")
		if err != nil {
			return err
		}
		if other != "" {
			t.Error("link escaped project")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	timestamp := int64(10)
	record.ServerRevision = 2
	record.UpdatedAt = timestamp
	record.TombstonedAt = &timestamp
	err = store.WithGatewayMemoryTx(ctx, func(tx *GatewayMemoryTx) error { return tx.UpdateMemoryState(ctx, record) })
	if err != nil {
		t.Fatal(err)
	}
	var nullProvenance bool
	if err := store.db.QueryRowContext(ctx, `SELECT provenance_json IS NULL FROM gateway_memories WHERE id=?`, record.ID).Scan(&nullProvenance); err != nil || !nullProvenance {
		t.Fatalf("state update changed null provenance: %v %v", nullProvenance, err)
	}
	err = store.WithGatewayMemoryTx(ctx, func(tx *GatewayMemoryTx) error {
		record.ProjectIdent = "missing"
		record.ID = "missing"
		return tx.InsertMemory(ctx, record)
	})
	if err == nil {
		t.Fatal("record accepted nonexistent project")
	}
}
