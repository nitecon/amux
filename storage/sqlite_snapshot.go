package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	_ "modernc.org/sqlite"
)

var sqliteTableName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// SQLiteSnapshot contains exact driver values for explicitly selected tables.
// TEXT values, including JSON documents, remain strings; SQL NULL remains nil.
type SQLiteSnapshot struct {
	SHA256      string
	UserVersion int64
	Tables      map[string]SQLiteTable
}

// SQLiteTable is a source table in column order. The order of Rows is the
// order returned by SQLite; callers should sort by domain keys when needed.
type SQLiteTable struct {
	Columns []string
	Rows    [][]any
}

// ReadSQLiteTables reads named tables from a stable SQLite export. It opens
// the source read-only and immutable, rejects a non-empty WAL, and verifies
// the database file did not change while the snapshot was read. It never runs
// migrations or writes to the source.
func ReadSQLiteTables(ctx context.Context, path string, tableNames []string) (SQLiteSnapshot, error) {
	if err := validateSQLiteTableNames(tableNames); err != nil {
		return SQLiteSnapshot{}, err
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return SQLiteSnapshot{}, fmt.Errorf("resolve SQLite source: %w", err)
	}
	if err := validateSQLiteSource(abs); err != nil {
		return SQLiteSnapshot{}, err
	}
	before, err := hashSQLiteFile(ctx, abs)
	if err != nil {
		return SQLiteSnapshot{}, err
	}
	if err := rejectSQLiteWAL(abs); err != nil {
		return SQLiteSnapshot{}, err
	}

	filePath := filepath.ToSlash(abs)
	if !strings.HasPrefix(filePath, "/") {
		filePath = "/" + filePath
	}
	u := url.URL{Scheme: "file", Path: filePath}
	query := url.Values{}
	query.Set("mode", "ro")
	query.Set("immutable", "1")
	u.RawQuery = query.Encode()
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return SQLiteSnapshot{}, fmt.Errorf("open SQLite source read-only: %w", err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	if _, err := db.ExecContext(ctx, "PRAGMA query_only = ON"); err != nil {
		return SQLiteSnapshot{}, fmt.Errorf("set SQLite source query-only: %w", err)
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return SQLiteSnapshot{}, fmt.Errorf("begin SQLite source snapshot: %w", err)
	}
	defer tx.Rollback()

	snapshot := SQLiteSnapshot{SHA256: before, Tables: make(map[string]SQLiteTable, len(tableNames))}
	if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&snapshot.UserVersion); err != nil {
		return SQLiteSnapshot{}, fmt.Errorf("read SQLite source version: %w", err)
	}
	for _, name := range tableNames {
		table, err := readSQLiteTable(ctx, tx, name)
		if err != nil {
			return SQLiteSnapshot{}, err
		}
		snapshot.Tables[name] = table
	}
	if err := tx.Commit(); err != nil {
		return SQLiteSnapshot{}, fmt.Errorf("finish SQLite source snapshot: %w", err)
	}
	after, err := hashSQLiteFile(ctx, abs)
	if err != nil {
		return SQLiteSnapshot{}, err
	}
	if after != before {
		return SQLiteSnapshot{}, errors.New("SQLite source changed during read; export a stable snapshot and retry")
	}
	if err := rejectSQLiteWAL(abs); err != nil {
		return SQLiteSnapshot{}, err
	}
	return snapshot, nil
}

func validateSQLiteTableNames(names []string) error {
	if len(names) == 0 {
		return errors.New("at least one SQLite table name is required")
	}
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		if !sqliteTableName.MatchString(name) {
			return fmt.Errorf("invalid SQLite table name %q", name)
		}
		if seen[name] {
			return fmt.Errorf("duplicate SQLite table name %q", name)
		}
		seen[name] = true
	}
	return nil
}

func validateSQLiteSource(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("inspect SQLite source: %w", err)
	}
	if !info.Mode().IsRegular() {
		return errors.New("SQLite source must be a regular file")
	}
	return nil
}

func rejectSQLiteWAL(path string) error {
	info, err := os.Stat(path + "-wal")
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect SQLite WAL: %w", err)
	}
	if info.Size() != 0 {
		return errors.New("SQLite source has a non-empty WAL; create a consistent standalone export before importing")
	}
	return nil
}

func hashSQLiteFile(ctx context.Context, path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("hash SQLite source: %w", err)
	}
	defer file.Close()
	hash := sha256.New()
	buffer := make([]byte, 128*1024)
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		count, readErr := file.Read(buffer)
		if count > 0 {
			if _, err := hash.Write(buffer[:count]); err != nil {
				return "", err
			}
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return "", fmt.Errorf("hash SQLite source: %w", readErr)
		}
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func readSQLiteTable(ctx context.Context, tx *sql.Tx, name string) (SQLiteTable, error) {
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name=?)`, name).Scan(&exists); err != nil {
		return SQLiteTable{}, fmt.Errorf("inspect SQLite table %q: %w", name, err)
	}
	if !exists {
		return SQLiteTable{}, fmt.Errorf("SQLite source is missing table %q", name)
	}
	rows, err := tx.QueryContext(ctx, `SELECT * FROM "`+name+`"`)
	if err != nil {
		return SQLiteTable{}, fmt.Errorf("read SQLite table %q: %w", name, err)
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		return SQLiteTable{}, fmt.Errorf("read SQLite table %q columns: %w", name, err)
	}
	table := SQLiteTable{Columns: columns, Rows: make([][]any, 0)}
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return SQLiteTable{}, err
		}
		values := make([]any, len(columns))
		pointers := make([]any, len(columns))
		for i := range values {
			pointers[i] = &values[i]
		}
		if err := rows.Scan(pointers...); err != nil {
			return SQLiteTable{}, fmt.Errorf("read SQLite table %q row: %w", name, err)
		}
		for i, value := range values {
			if bytes, ok := value.([]byte); ok {
				values[i] = append([]byte(nil), bytes...)
			}
		}
		table.Rows = append(table.Rows, values)
	}
	if err := rows.Err(); err != nil {
		return SQLiteTable{}, fmt.Errorf("read SQLite table %q rows: %w", name, err)
	}
	return table, nil
}
