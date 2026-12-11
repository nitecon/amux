package storage

import (
	"context"
	"path/filepath"
	"testing"
)

func TestGatewayMemoryRecordReads(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "records.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.InsertProject(ctx, Project{Ident: "p", ChannelName: "p", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	for _, record := range []GatewayMemory{{ID: "a", ProjectIdent: "p", ServerRevision: 1, Content: "first", MemoryType: "project", Tags: []string{"tag"}, ContentHash: "a", CreatedAt: 1, UpdatedAt: 1}, {ID: "b", ProjectIdent: "p", ServerRevision: 2, Content: "second", MemoryType: "project", Tags: []string{}, ContentHash: "b", CreatedAt: 2, UpdatedAt: 2}} {
		if err := store.WithGatewayMemoryTx(ctx, func(tx *GatewayMemoryTx) error { return tx.InsertMemory(ctx, record) }); err != nil {
			t.Fatal(err)
		}
	}
	err = store.WithGatewayMemoryTx(ctx, func(tx *GatewayMemoryTx) error {
		records, err := tx.SearchRecords(ctx, "p", GatewayMemoryCriteria{TagPattern: `%"tag"%`, Limit: 5})
		if err != nil {
			return err
		}
		if len(records) != 1 || records[0].ID != "a" {
			t.Errorf("filtered records: %+v", records)
		}
		records, err = tx.RecordsAfterRevision(ctx, "p", 1, false, 2)
		if err != nil {
			return err
		}
		if len(records) != 1 || records[0].ID != "b" {
			t.Errorf("revision page: %+v", records)
		}
		version, exists, err := tx.MemoryVersion(ctx, "p", "b")
		if err != nil {
			return err
		}
		if !exists || version.Revision != 2 || version.ContentHash != "b" {
			t.Errorf("version: %+v", version)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := store.GatewayMemoryProjectRows(ctx)
	if err != nil || len(rows) != 1 || rows[0].ProjectIdent != "p" || rows[0].MemoryCount != 2 || rows[0].ServerRevision != 2 {
		t.Fatalf("rows: %+v %v", rows, err)
	}
}
