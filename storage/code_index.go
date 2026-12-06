package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

const codeIndexMigration = 51
const codeIndexRelationshipsMigration = 52

// CodeIndex is one checkout's current persisted source index.
type CodeIndex struct {
	ProjectIdent       string          `json:"project_ident"`
	OwnerScope         string          `json:"-"`
	CheckoutID         string          `json:"checkout_id"`
	Repository         string          `json:"repository"`
	Revision           string          `json:"revision"`
	ContentFingerprint string          `json:"content_fingerprint"`
	ParserVersion      string          `json:"parser_version"`
	Files              []CodeIndexFile `json:"files"`
}

// CodeIndexKey selects one authenticated owner's snapshot for a checkout.
type CodeIndexKey struct {
	ProjectIdent string
	OwnerScope   string
	CheckoutID   string
}

type CodeIndexFile struct {
	Path          string          `json:"path"`
	ContentHash   string          `json:"content_hash"`
	Language      string          `json:"language"`
	ModifiedAt    int64           `json:"modified_at"`
	Symbols       json.RawMessage `json:"symbols"`
	Relationships json.RawMessage `json:"relationships"`
}

func migrateCodeIndex(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS code_indexes (
 project_ident TEXT NOT NULL REFERENCES projects(ident) ON DELETE CASCADE,
 owner_scope TEXT NOT NULL,
 checkout_id TEXT NOT NULL, repository TEXT NOT NULL, revision TEXT NOT NULL,
 content_fingerprint TEXT NOT NULL, parser_version TEXT NOT NULL,
 PRIMARY KEY(project_ident, owner_scope, checkout_id));
 CREATE TABLE IF NOT EXISTS code_index_files (
 project_ident TEXT NOT NULL, owner_scope TEXT NOT NULL, checkout_id TEXT NOT NULL, path TEXT NOT NULL,
 content_hash TEXT NOT NULL, language TEXT NOT NULL, modified_at INTEGER NOT NULL, symbols BLOB NOT NULL,
 PRIMARY KEY(project_ident, owner_scope, checkout_id, path),
 FOREIGN KEY(project_ident, owner_scope, checkout_id) REFERENCES code_indexes(project_ident, owner_scope, checkout_id) ON DELETE CASCADE);
 INSERT OR IGNORE INTO amux_go_migrations(version) VALUES(?)`, codeIndexMigration)
	return err
}

func migrateCodeIndexRelationships(ctx context.Context, tx *sql.Tx) error {
	var applied bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM amux_go_migrations WHERE version=?)`, codeIndexRelationshipsMigration).Scan(&applied); err != nil {
		return err
	}
	if applied {
		return nil
	}
	found, err := sqliteTableHasColumn(ctx, tx, "code_index_files", "relationships")
	if err != nil {
		return err
	}
	if !found {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE code_index_files ADD COLUMN relationships BLOB`); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO amux_go_migrations(version) VALUES(?)`, codeIndexRelationshipsMigration)
	return err
}

// SaveCodeIndex atomically replaces a checkout snapshot and its files.
func (s *Store) SaveCodeIndex(ctx context.Context, index CodeIndex) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `INSERT INTO code_indexes(project_ident, owner_scope, checkout_id, repository, revision, content_fingerprint, parser_version)
 VALUES(?,?,?,?,?,?,?) ON CONFLICT(project_ident, owner_scope, checkout_id) DO UPDATE SET
 repository=excluded.repository, revision=excluded.revision, content_fingerprint=excluded.content_fingerprint, parser_version=excluded.parser_version`,
		index.ProjectIdent, index.OwnerScope, index.CheckoutID, index.Repository, index.Revision, index.ContentFingerprint, index.ParserVersion)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM code_index_files WHERE project_ident=? AND owner_scope=? AND checkout_id=?`, index.ProjectIdent, index.OwnerScope, index.CheckoutID); err != nil {
		return err
	}
	for _, file := range index.Files {
		_, err = tx.ExecContext(ctx, `INSERT INTO code_index_files(project_ident, owner_scope, checkout_id, path, content_hash, language, modified_at, symbols, relationships) VALUES(?,?,?,?,?,?,?,?,?)`,
			index.ProjectIdent, index.OwnerScope, index.CheckoutID, file.Path, file.ContentHash, file.Language, file.ModifiedAt, []byte(file.Symbols), []byte(file.Relationships))
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

// CodeIndex returns nil when no snapshot exists for this project and checkout.
func (s *Store) CodeIndex(ctx context.Context, key CodeIndexKey) (*CodeIndex, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	index := &CodeIndex{ProjectIdent: key.ProjectIdent, OwnerScope: key.OwnerScope, CheckoutID: key.CheckoutID, Files: []CodeIndexFile{}}
	err = tx.QueryRowContext(ctx, `SELECT repository, revision, content_fingerprint, parser_version FROM code_indexes WHERE project_ident=? AND owner_scope=? AND checkout_id=?`, key.ProjectIdent, key.OwnerScope, key.CheckoutID).Scan(&index.Repository, &index.Revision, &index.ContentFingerprint, &index.ParserVersion)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT path, content_hash, language, modified_at, symbols, relationships FROM code_index_files WHERE project_ident=? AND owner_scope=? AND checkout_id=? ORDER BY path`, key.ProjectIdent, key.OwnerScope, key.CheckoutID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var file CodeIndexFile
		var relationships []byte
		if err = rows.Scan(&file.Path, &file.ContentHash, &file.Language, &file.ModifiedAt, &file.Symbols, &relationships); err != nil {
			rows.Close()
			return nil, err
		}
		file.Relationships = json.RawMessage(relationships)
		index.Files = append(index.Files, file)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if err = rows.Close(); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return index, nil
}

// DeleteCodeIndex removes only the selected checkout snapshot and its files.
func (s *Store) DeleteCodeIndex(ctx context.Context, key CodeIndexKey) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM code_indexes WHERE project_ident=? AND owner_scope=? AND checkout_id=?`, key.ProjectIdent, key.OwnerScope, key.CheckoutID)
	return err
}
