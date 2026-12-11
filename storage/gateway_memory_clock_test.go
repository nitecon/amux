package storage

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
)

func TestMemoryClockDeleteRollbackAndMigration(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "gateway.db")
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.InsertProject(ctx, Project{Ident: "p", ChannelName: "p", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	err = s.WithGatewayMemoryTx(ctx, func(tx *GatewayMemoryTx) error {
		if err := tx.InsertMemory(ctx, GatewayMemory{ID: "y", ProjectIdent: "p", ServerRevision: 6, Content: "other", MemoryType: "user", ContentHash: "h2", CreatedAt: 1, UpdatedAt: 1}); err != nil {
			return err
		}
		return tx.InsertMemory(ctx, GatewayMemory{ID: "x", ProjectIdent: "p", ServerRevision: 7, Content: "secret", MemoryType: "user", ContentHash: "h", CreatedAt: 1, UpdatedAt: 1})
	})
	if err != nil {
		t.Fatal(err)
	}
	err = s.WithGatewayMemoryTx(ctx, func(tx *GatewayMemoryTx) error {
		ok, err := tx.ReplaceMemorySearch(ctx, "p", GatewayMemorySearchDocument{MemoryID: "x", ServerRevision: 7, ProjectionVersion: 1, ModelIdentity: "test", Dimension: 1}, []GatewayMemorySearchSegment{{Ordinal: 0, Searchable: "secret"}})
		if !ok && err == nil {
			t.Error("projection not inserted")
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	err = s.WithGatewayMemoryTx(ctx, func(tx *GatewayMemoryTx) error { return tx.DeleteMemory(ctx, "other", "x", 8) })
	if !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("foreign delete: %v", err)
	}
	var beforeRollback int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM gateway_memory_segments_fts`).Scan(&beforeRollback); err != nil || beforeRollback != 1 {
		t.Fatalf("foreign delete altered FTS: %d, %v", beforeRollback, err)
	}
	rollback := errors.New("rollback")
	err = s.WithGatewayMemoryTx(ctx, func(tx *GatewayMemoryTx) error {
		if err := tx.DeleteMemory(ctx, "p", "x", 8); err != nil {
			return err
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	err = s.WithGatewayMemoryTx(ctx, func(tx *GatewayMemoryTx) error {
		r, found, err := tx.Memory(ctx, "p", "x")
		if err != nil {
			return err
		}
		if !found || r.Content != "secret" {
			t.Error("rollback removed record")
		}
		rev, err := tx.Revision(ctx, "p")
		if rev != 7 {
			t.Errorf("rollback clock %d", rev)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	err = s.WithGatewayMemoryTx(ctx, func(tx *GatewayMemoryTx) error { return tx.DeleteMemory(ctx, "p", "x", 8) })
	if err != nil {
		t.Fatal(err)
	}
	rows, err := s.GatewayMemoryProjectRows(ctx)
	if err != nil || len(rows) != 1 || rows[0].MemoryCount != 1 || rows[0].ServerRevision != 8 {
		t.Fatalf("project clock after deleting newest: %+v, %v", rows, err)
	}
	var remainingFTS int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM gateway_memory_segments_fts`).Scan(&remainingFTS); err != nil || remainingFTS != 0 {
		t.Fatalf("deleted FTS count %d: %v", remainingFTS, err)
	}
	err = s.WithGatewayMemoryTx(ctx, func(tx *GatewayMemoryTx) error {
		_, found, err := tx.Memory(ctx, "p", "x")
		if found {
			t.Error("record retained")
		}
		if err != nil {
			return err
		}
		rev, err := tx.Revision(ctx, "p")
		if rev != 8 {
			t.Errorf("clock after delete %d", rev)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	// Recreate pre-migration state: a tombstoned record with derived FTS data.
	if _, err = s.db.ExecContext(ctx, `INSERT INTO gateway_memories(id,project_ident,server_revision,content,memory_type,tags,content_hash,created_at,updated_at,tombstoned_at) VALUES('old','p',9,'old secret','user','[]','h',1,1,1); INSERT INTO gateway_memory_search_segments(id,memory_id,segment_no) VALUES(99,'old',0); INSERT INTO gateway_memory_segments_fts(rowid,searchable) VALUES(99,'oldsecret'); DROP TABLE gateway_memory_clocks; DELETE FROM amux_go_migrations WHERE version=55`); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var count int
	if err = s.db.QueryRowContext(ctx, `SELECT count(*) FROM gateway_memory_segments_fts WHERE rowid=99`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("orphan FTS %d: %v", count, err)
	}
	err = s.WithGatewayMemoryTx(ctx, func(tx *GatewayMemoryTx) error {
		_, found, err := tx.Memory(ctx, "p", "old")
		if found {
			t.Error("tombstone retained")
		}
		if err != nil {
			return err
		}
		rev, err := tx.Revision(ctx, "p")
		if rev != 9 {
			t.Errorf("migration clock %d", rev)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}
