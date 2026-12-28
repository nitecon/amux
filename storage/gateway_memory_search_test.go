package storage

import (
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func searchStore(t *testing.T) *Store {
	t.Helper()
	store, err := openTestStore(t.Context(), filepath.Join(t.TempDir(), "search.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	for _, project := range []string{"alpha", "beta", "empty"} {
		if err := store.InsertProject(t.Context(), Project{Ident: project, ChannelName: project, Kind: "adhoc"}); err != nil {
			t.Fatal(err)
		}
	}
	return store
}

func insertSearchMemory(t *testing.T, tx *GatewayMemoryTx, project, id string, revision int64) GatewayMemory {
	t.Helper()
	record := GatewayMemory{ID: id, ProjectIdent: project, ServerRevision: revision, Content: "source " + id, MemoryType: "project", Tags: []string{}, ContentHash: "hash-" + id, CreatedAt: 1, UpdatedAt: 1}
	if err := tx.InsertMemory(t.Context(), record); err != nil {
		t.Fatal(err)
	}
	return record
}

func replaceSearchMemory(t *testing.T, tx *GatewayMemoryTx, project, id string, revision int64, text ...string) {
	t.Helper()
	doc := GatewayMemorySearchDocument{MemoryID: id, ServerRevision: revision, ProjectionVersion: 2, ModelIdentity: "model-a", Dimension: 2, Vector: []byte{1, 2, 3}}
	segments := make([]GatewayMemorySearchSegment, len(text))
	for i, value := range text {
		segments[i] = GatewayMemorySearchSegment{Ordinal: i, Searchable: value}
	}
	ok, err := tx.ReplaceMemorySearch(t.Context(), project, doc, segments)
	if err != nil || !ok {
		t.Fatalf("replace %s: ok=%v error=%v", id, ok, err)
	}
}

func TestGatewayMemorySearchCorpusScopesPagingAndLexical(t *testing.T) {
	ctx := t.Context()
	s := searchStore(t)
	err := s.WithGatewayMemoryTx(ctx, func(tx *GatewayMemoryTx) error {
		insertSearchMemory(t, tx, "alpha", "a1", 1)
		insertSearchMemory(t, tx, "alpha", "a2", 2)
		insertSearchMemory(t, tx, "beta", "0beta", 1)
		replaceSearchMemory(t, tx, "alpha", "a2", 2, "needle", "needle")
		replaceSearchMemory(t, tx, "beta", "0beta", 1, "needle")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	err = s.WithGatewayMemoryTx(ctx, func(tx *GatewayMemoryTx) error {
		empty, err := tx.SearchCorpus(ctx, nil, "", 10)
		if err != nil || len(empty) != 0 {
			t.Fatalf("empty scope corpus=%+v err=%v", empty, err)
		}
		page, err := tx.SearchCorpus(ctx, []string{"alpha"}, "", 1)
		if err != nil || len(page) != 1 || page[0].Record.ID != "a1" || page[0].Document != nil {
			t.Fatalf("first page=%+v err=%v", page, err)
		}
		page, err = tx.SearchCorpus(ctx, []string{"alpha"}, page[0].Record.ID, 1)
		if err != nil || len(page) != 1 || page[0].Record.ID != "a2" || page[0].Document == nil || !reflect.DeepEqual(page[0].Document.Vector, []byte{1, 2, 3}) {
			t.Fatalf("second page=%+v err=%v", page, err)
		}
		page, err = tx.SearchCorpus(ctx, []string{"alpha", "beta"}, "", 1)
		if err != nil || len(page) != 1 || page[0].Record.ID != "0beta" {
			t.Fatalf("beta page=%+v err=%v", page, err)
		}
		hits, err := tx.SearchLexical(ctx, []string{"alpha"}, "needle", 2, "model-a", 1)
		if err != nil || len(hits) != 1 || hits[0].ID != "a2" || hits[0].Ordinal != 0 {
			t.Fatalf("authorized limit=%+v err=%v", hits, err)
		}
		hits, err = tx.SearchLexical(ctx, []string{"alpha", "beta"}, "needle", 2, "model-a", 10)
		if err != nil || len(hits) != 3 || hits[0].ID != "0beta" || hits[1].ID != "a2" || hits[1].Ordinal != 0 || hits[2].ID != "a2" || hits[2].Ordinal != 1 {
			t.Fatalf("stable FTS ties=%+v err=%v", hits, err)
		}
		if hits, err := tx.SearchLexical(ctx, nil, "needle", 2, "model-a", 10); err != nil || len(hits) != 0 {
			t.Fatalf("empty scope FTS=%+v err=%v", hits, err)
		}
		if hits, err := tx.SearchLexical(ctx, []string{"alpha"}, "needle", 2, "other", 10); err != nil || len(hits) != 0 {
			t.Fatalf("model filter=%+v err=%v", hits, err)
		}
		if hits, err := tx.SearchLexical(ctx, []string{"alpha"}, "needle", 3, "model-a", 10); err != nil || len(hits) != 0 {
			t.Fatalf("version filter=%+v err=%v", hits, err)
		}
		if _, err := tx.SearchLexical(ctx, []string{"alpha"}, `"unterminated`, 2, "model-a", 10); err == nil {
			t.Fatal("invalid MATCH did not return an error")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestGatewayMemorySearchGuardAndAtomicReplacement(t *testing.T) {
	ctx := t.Context()
	s := searchStore(t)
	var record GatewayMemory
	if err := s.WithGatewayMemoryTx(ctx, func(tx *GatewayMemoryTx) error {
		record = insertSearchMemory(t, tx, "alpha", "a1", 1)
		replaceSearchMemory(t, tx, "alpha", "a1", 1, "original needle")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	doc := GatewayMemorySearchDocument{MemoryID: "a1", ServerRevision: 1, ProjectionVersion: 2, ModelIdentity: "model-a", Dimension: 2}
	if err := s.WithGatewayMemoryTx(ctx, func(tx *GatewayMemoryTx) error {
		for _, attempt := range []struct {
			project  string
			revision int64
		}{{"beta", 1}, {"alpha", 9}} {
			doc.ServerRevision = attempt.revision
			if ok, err := tx.ReplaceMemorySearch(ctx, attempt.project, doc, nil); err != nil || ok {
				t.Fatalf("guard %+v: %v %v", attempt, ok, err)
			}
		}
		doc.ServerRevision = 1
		if ok, err := tx.ReplaceMemorySearch(ctx, "alpha", doc, []GatewayMemorySearchSegment{{Ordinal: 0, Searchable: "new"}, {Ordinal: 0, Searchable: "duplicate"}}); err == nil || ok {
			t.Fatalf("duplicate ordinals=%v %v", ok, err)
		}
		// Deliberately handle the error and commit: the savepoint must retain the old projection.
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	rollback := errors.New("rollback")
	if err := s.WithGatewayMemoryTx(ctx, func(tx *GatewayMemoryTx) error {
		replaceSearchMemory(t, tx, "alpha", "a1", 1, "replacement")
		return rollback
	}); !errors.Is(err, rollback) {
		t.Fatalf("rollback=%v", err)
	}
	if err := s.WithGatewayMemoryTx(ctx, func(tx *GatewayMemoryTx) error {
		hits, err := tx.SearchLexical(ctx, []string{"alpha"}, "original", 2, "model-a", 10)
		if err != nil || len(hits) != 1 || hits[0].ID != "a1" {
			t.Fatalf("old projection lost=%+v %v", hits, err)
		}
		record.ServerRevision = 2 // Metadata-only change invalidates the old revision.
		if err := tx.UpdateMemoryState(ctx, record); err != nil {
			return err
		}
		if hits, err := tx.SearchLexical(ctx, []string{"alpha"}, "original", 2, "model-a", 10); err != nil || len(hits) != 0 {
			t.Fatalf("stale revision visible=%+v %v", hits, err)
		}
		rows, err := tx.SearchCorpus(ctx, []string{"alpha"}, "", 10)
		if err != nil || len(rows) != 1 || rows[0].Document == nil || rows[0].Document.ServerRevision != 1 || rows[0].Record.ServerRevision != 2 {
			t.Fatalf("stale projection not observable=%+v %v", rows, err)
		}
		doc.ServerRevision = 1
		if ok, err := tx.ReplaceMemorySearch(ctx, "alpha", doc, nil); err != nil || ok {
			t.Fatalf("stale replace=%v %v", ok, err)
		}
		replaceSearchMemory(t, tx, "alpha", "a1", 2, "fresh")
		now := int64(10)
		record.ServerRevision, record.TombstonedAt = 3, &now
		if err := tx.UpdateMemoryState(ctx, record); err != nil {
			return err
		}
		doc.ServerRevision = 3
		if ok, err := tx.ReplaceMemorySearch(ctx, "alpha", doc, nil); err != nil || ok {
			t.Fatalf("tombstone replace=%v %v", ok, err)
		}
		if rows, err := tx.SearchCorpus(ctx, []string{"alpha"}, "", 10); err != nil || len(rows) != 0 {
			t.Fatalf("tombstone corpus=%+v %v", rows, err)
		}
		if hits, err := tx.SearchLexical(ctx, []string{"alpha"}, "fresh", 2, "model-a", 10); err != nil || len(hits) != 0 {
			t.Fatalf("tombstone FTS=%+v %v", hits, err)
		}
		if err := tx.InvalidateMemorySearch(ctx, "a1"); err != nil {
			return err
		}
		var count int
		if err := tx.tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM gateway_memory_segments_fts`).Scan(&count); err != nil || count != 0 {
			t.Fatalf("FTS rows after invalidation=%d %v", count, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestGatewayMemorySearchProjectDeletionRemovesFTSStatistics(t *testing.T) {
	ctx := t.Context()
	s := searchStore(t)
	if err := s.WithGatewayMemoryTx(ctx, func(tx *GatewayMemoryTx) error {
		insertSearchMemory(t, tx, "alpha", "a1", 1)
		insertSearchMemory(t, tx, "beta", "b1", 1)
		replaceSearchMemory(t, tx, "alpha", "a1", 1, "needle other")
		replaceSearchMemory(t, tx, "beta", "b1", 1, strings.Repeat("needle ", 20))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if deleted, err := s.DeleteProject(ctx, "beta", "beta"); err != nil || !deleted {
		t.Fatalf("delete=%v %v", deleted, err)
	}
	var got GatewayMemoryLexicalHit
	if err := s.WithGatewayMemoryTx(ctx, func(tx *GatewayMemoryTx) error {
		var count int
		if err := tx.tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM gateway_memory_segments_fts`).Scan(&count); err != nil || count != 1 {
			t.Fatalf("FTS after deletion=%d %v", count, err)
		}
		hits, err := tx.SearchLexical(ctx, []string{"alpha", "beta"}, "needle", 2, "model-a", 10)
		if err != nil || len(hits) != 1 || hits[0].ID != "a1" {
			t.Fatalf("hits after deletion=%+v %v", hits, err)
		}
		got = hits[0]
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	fresh := searchStore(t)
	if err := fresh.WithGatewayMemoryTx(ctx, func(tx *GatewayMemoryTx) error {
		insertSearchMemory(t, tx, "alpha", "a1", 1)
		replaceSearchMemory(t, tx, "alpha", "a1", 1, "needle other")
		hits, err := tx.SearchLexical(ctx, []string{"alpha"}, "needle", 2, "model-a", 10)
		if err != nil || len(hits) != 1 || hits[0].Score != got.Score {
			t.Fatalf("deleted corpus score=%+v fresh=%+v err=%v", got, hits, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestGatewayMemorySearchPersistsAcrossReopen(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "search.db")
	store, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.InsertProject(ctx, Project{Ident: "alpha", ChannelName: "alpha", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	heading := "Section / Child"
	if err := store.WithGatewayMemoryTx(ctx, func(tx *GatewayMemoryTx) error {
		insertSearchMemory(t, tx, "alpha", "a1", 1)
		ok, err := tx.ReplaceMemorySearch(ctx, "alpha", GatewayMemorySearchDocument{MemoryID: "a1", ServerRevision: 1, ProjectionVersion: 2, ModelIdentity: "model-a", Dimension: 2, Vector: []byte{1, 2, 3}}, []GatewayMemorySearchSegment{{Ordinal: 4, HeadingPath: &heading, Searchable: "running café"}})
		if err != nil || !ok {
			t.Fatalf("replace=%v %v", ok, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.WithGatewayMemoryTx(ctx, func(tx *GatewayMemoryTx) error {
		rows, err := tx.SearchCorpus(ctx, []string{"alpha"}, "", 10)
		if err != nil || len(rows) != 1 || rows[0].Document == nil || rows[0].Document.ModelIdentity != "model-a" || rows[0].Document.Dimension != 2 || !reflect.DeepEqual(rows[0].Document.Vector, []byte{1, 2, 3}) {
			t.Fatalf("reopened document=%+v %v", rows, err)
		}
		hits, err := tx.SearchLexical(ctx, []string{"alpha"}, "run AND cafe", 2, "model-a", 10)
		if err != nil || len(hits) != 1 || hits[0].ID != "a1" || hits[0].Ordinal != 4 {
			t.Fatalf("reopened porter/unicode FTS=%+v %v", hits, err)
		}
		var stored string
		if err := tx.tx.QueryRowContext(ctx, `SELECT heading_path FROM gateway_memory_search_segments WHERE memory_id=? AND segment_no=4`, "a1").Scan(&stored); err != nil || stored != heading {
			t.Fatalf("stored heading=%q %v", stored, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
