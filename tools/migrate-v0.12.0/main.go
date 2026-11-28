// Command migrate-v0.12.0 converts v0.11 transcripts on a quiesced gateway.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite"
)

type archiveRoots []string

func (r *archiveRoots) String() string { return fmt.Sprint([]string(*r)) }
func (r *archiveRoots) Set(s string) error {
	if s == "" {
		return errors.New("archive root cannot be empty")
	}
	path, err := filepath.Abs(s)
	if err == nil {
		*r = append(*r, path)
	}
	return err
}

func main() {
	var roots archiveRoots
	var database, mapping string
	var apply bool
	flag.StringVar(&database, "database", "", "Gateway SQLite file with the Release B schema initialized")
	flag.StringVar(&mapping, "standalone-map", "", "JSON object keyed by legacy standalone conversation UUID")
	flag.Var(&roots, "archive-root", "Collected device transcript directory (repeat for each root)")
	flag.BoolVar(&apply, "apply", false, "Commit verified history and delete superseded source records and collected files")
	flag.Parse()
	if database == "" || flag.NArg() != 0 {
		flag.Usage()
		os.Exit(2)
	}
	err := run(context.Background(), database, mapping, roots, apply, os.Stdout)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, database, mapping string, roots []string, apply bool, out io.Writer) error {
	path, err := filepath.Abs(database)
	if err != nil {
		return err
	}
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(path)}
	values := url.Values{"mode": {"rw"}, "_pragma": {"foreign_keys(1)", "busy_timeout(5000)"}, "_txlock": {"immediate"}}
	u.RawQuery = values.Encode()
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, table := range []string{"amux_threads", "amux_thread_events", "amux_agents", "amux_agent_sessions"} {
		if ok, err := hasTable(ctx, tx, table); err != nil {
			return err
		} else if !ok {
			return fmt.Errorf("initialize the Release B schema before importing: missing %s", table)
		}
	}
	done, err := hasTable(ctx, tx, "v012_import_complete")
	if err != nil {
		return err
	}
	if done {
		if err = tx.Rollback(); err != nil {
			return err
		}
		fmt.Fprintln(out, "SQLite import already verified and committed.")
		if apply {
			return finishArchiveCleanup(ctx, db)
		}
		return nil
	}
	mappings := map[string]standaloneMapping{}
	if mapping != "" {
		data, err := os.ReadFile(mapping)
		if err != nil {
			return err
		}
		if err = json.Unmarshal(data, &mappings); err != nil {
			return err
		}
	}
	threads, archives, err := legacyInventory(ctx, tx, roots)
	if err != nil {
		return err
	}
	if err := includeUnsettledCommands(ctx, tx, threads); err != nil {
		return err
	}
	destinations, err := planImport(ctx, tx, threads, mappings)
	if err != nil {
		return err
	}
	total := 0
	for _, d := range destinations {
		if err := importDestination(ctx, tx, d); err != nil {
			return err
		}
		for _, source := range d.Sources {
			total += len(source.Events)
		}
	}
	fmt.Fprintf(out, "Verified %d source conversations, %d destination conversations and %d entries across SQLite and %d archive files.\n", len(threads), len(destinations), total, len(archives))
	if !apply {
		fmt.Fprintln(out, "Dry run complete. Database changes rolled back and sources retained.")
		return tx.Rollback()
	}
	// Receipt and source retirement share the transaction with verified writes.
	if _, err = tx.ExecContext(ctx, `CREATE TABLE v012_import_files(path TEXT PRIMARY KEY,digest TEXT NOT NULL);
CREATE TABLE v012_import_complete(source_count INTEGER NOT NULL,destination_count INTEGER NOT NULL,event_count INTEGER NOT NULL)`); err != nil {
		return err
	}
	for _, a := range archives {
		path, err := filepath.Abs(a.Path)
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO v012_import_files(path,digest) VALUES(?,?)", path, a.Digest); err != nil {
			return err
		}
	}
	for _, table := range []string{"amux_conversation_command_changes", "amux_conversation_commands", "amux_assignment_runs", "task_revoked_conversations", "amux_fleet_conversations", "amux_conversation_events", "amux_conversations"} {
		exists, err := hasTable(ctx, tx, table)
		if err != nil {
			return err
		}
		if exists {
			if _, err := tx.ExecContext(ctx, "DELETE FROM "+table); err != nil {
				return fmt.Errorf("retire %s: %w", table, err)
			}
		}
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO v012_import_complete VALUES(?,?,?)", len(threads), len(destinations), total); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	return finishArchiveCleanup(ctx, db)
}

func hasTable(ctx context.Context, tx *sql.Tx, name string) (bool, error) {
	var exists bool
	err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name=?)", name).Scan(&exists)
	return exists, err
}

func finishArchiveCleanup(ctx context.Context, db *sql.DB) error {
	rows, err := db.QueryContext(ctx, "SELECT path,digest FROM v012_import_files ORDER BY path")
	if err != nil {
		return err
	}
	type record struct{ path, digest string }
	var files []record
	for rows.Next() {
		var f record
		if err = rows.Scan(&f.path, &f.digest); err != nil {
			break
		}
		files = append(files, f)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return err
	}
	for _, f := range files {
		info, err := os.Lstat(f.path)
		if err == nil {
			if !info.Mode().IsRegular() {
				return fmt.Errorf("archive replaced since verification: %s", f.path)
			}
			data, err := os.ReadFile(f.path)
			if err != nil {
				return err
			}
			hash := sha256.Sum256(data)
			expected, err := hex.DecodeString(f.digest)
			if err != nil || !bytes.Equal(hash[:], expected) {
				return fmt.Errorf("archive changed since verification: %s", f.path)
			}
			if err = os.Remove(f.path); err != nil {
				return err
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if _, err = db.ExecContext(ctx, "DELETE FROM v012_import_files WHERE path=? AND digest=?", f.path, f.digest); err != nil {
			return err
		}
	}
	return nil
}
