package storage

import (
	"context"
	"database/sql"
	"fmt"

	_ "modernc.org/sqlite"
)

// KnowledgeSearchSegment is one transient full-text row supplied by tools.
type KnowledgeSearchSegment struct {
	ID                   int64
	Title, Heading, Text string
}

// KnowledgeSearchHit contains a scratch row ID and SQLite's raw BM25 score.
type KnowledgeSearchHit struct {
	ID   int64
	Rank float64
}

// SearchKnowledgeScratch indexes and searches only these transient rows. It
// never touches the gateway database or persists source content.
func SearchKnowledgeScratch(ctx context.Context, segments []KnowledgeSearchSegment, query string) ([]KnowledgeSearchHit, error) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return nil, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err = db.ExecContext(ctx, `PRAGMA temp_store=MEMORY`); err != nil {
		return nil, err
	}
	if _, err = db.ExecContext(ctx, `CREATE VIRTUAL TABLE segments USING fts5(title, heading_path, text)`); err != nil {
		return nil, fmt.Errorf("create knowledge scratch index: %w", err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO segments(rowid,title,heading_path,text) VALUES(?,?,?,?)`)
	if err != nil {
		return nil, err
	}
	for _, segment := range segments {
		if _, err = stmt.ExecContext(ctx, segment.ID, segment.Title, segment.Heading, segment.Text); err != nil {
			stmt.Close()
			return nil, err
		}
	}
	if err = stmt.Close(); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT rowid,bm25(segments) FROM segments WHERE segments MATCH ?`, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	hits := []KnowledgeSearchHit{}
	for rows.Next() {
		var hit KnowledgeSearchHit
		if err = rows.Scan(&hit.ID, &hit.Rank); err != nil {
			return nil, err
		}
		hits = append(hits, hit)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	return hits, nil
}
