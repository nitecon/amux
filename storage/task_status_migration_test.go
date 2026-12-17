package storage

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

func TestMigrateLegacyTaskStatusPreservesDatabase(t *testing.T) {
	for _, fixture := range []struct{ name, check string }{
		{"old three", `CHECK(status IN ('todo','in_progress','done'))`},
		{"old four", `CHECK(status IN ('todo','in_progress','done','cancelled'))`},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			path, db := legacyStatusFixture(t, fixture.check)
			if err := migrateLegacyTaskStatus(context.Background(), db, path); err != nil {
				t.Fatal(err)
			}
			assertEqual(t, db, "SELECT title FROM tasks WHERE id='t1'", "kept title")
			assertEqual(t, db, "SELECT content FROM task_comments WHERE id='c1'", "kept comment")
			assertEqual(t, db, "SELECT detail FROM task_history WHERE task_id='t1'", "kept history")
			assertEqual(t, db, "SELECT marker FROM external_rows WHERE id=1", "kept external row")
			assertEqual(t, db, "SELECT task_title FROM task_title_view WHERE id='t1'", "kept title")
			if _, err := db.Exec("UPDATE external_rows SET marker='triggered' WHERE id=1"); err != nil {
				t.Fatalf("external trigger failed: %v", err)
			}
			assertEqual(t, db, "SELECT title FROM tasks WHERE id='t1'", "triggered")
			assertEqual(t, db, "SELECT rowid FROM tasks WHERE id='t1'", int64(55))
			if _, err := db.Exec("UPDATE tasks SET status='user_review' WHERE id='t1'"); err != nil {
				t.Fatalf("widened status rejected: %v", err)
			}
			assertEqual(t, db, "SELECT count(*) FROM task_audit WHERE task_id='t1'", int64(1))
			assertEqual(t, db, "SELECT count(*) FROM task_comments WHERE task_id='t1'", int64(1))
			assertEqual(t, db, "SELECT count(*) FROM sqlite_master WHERE type='index' AND name='tasks_title_idx'", int64(1))
			assertEqual(t, db, "SELECT count(*) FROM sqlite_master WHERE type='trigger' AND name='tasks_audit_update'", int64(1))
			assertEqual(t, db, "SELECT count(*) FROM sqlite_master WHERE type='trigger' AND name='external_task_update'", int64(1))
			assertEqual(t, db, "SELECT count(*) FROM sqlite_master WHERE type='view' AND name='task_title_view'", int64(1))
			assertEqual(t, db, "SELECT count(*) FROM pragma_foreign_key_check", int64(0))
			assertEqual(t, db, "PRAGMA foreign_keys", int64(1))
			assertEqual(t, db, "PRAGMA legacy_alter_table", int64(0))
			assertEqual(t, db, "PRAGMA user_version", int64(91))

			backups, err := filepath.Glob(filepath.Join(filepath.Dir(path), ".task-status-backup-*", "database.sqlite"))
			if err != nil || len(backups) != 1 {
				t.Fatalf("backups %v: %v", backups, err)
			}
			info, err := os.Stat(backups[0])
			if err != nil {
				t.Fatal(err)
			}
			if runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
				t.Fatalf("backup mode %o, want 600", info.Mode().Perm())
			}
			backupDirInfo, err := os.Stat(filepath.Dir(backups[0]))
			if err != nil || (runtime.GOOS != "windows" && backupDirInfo.Mode().Perm() != 0700) {
				t.Fatalf("backup directory mode %v: %v", backupDirInfo, err)
			}
			backup, err := sql.Open("sqlite", backups[0])
			if err != nil {
				t.Fatal(err)
			}
			defer backup.Close()
			assertEqual(t, backup, "SELECT title FROM tasks WHERE id='t1'", "kept title")
			assertSchemaContains(t, backup, fixture.check)
			assertEqual(t, backup, "PRAGMA user_version", int64(91))
		})
	}
}

func TestMigrateLegacyTaskStatusSkipAndReject(t *testing.T) {
	tests := []struct {
		name    string
		schema  string
		wantErr string
	}{
		{name: "fresh"},
		{name: "current schema", schema: "CREATE TABLE tasks(id TEXT,status TEXT " + currentTaskStatusCheck + ")"},
		{name: "unknown uppercase literal", schema: "CREATE TABLE tasks(id TEXT,status TEXT CHECK(status IN ('TODO','in_progress','done')))", wantErr: "unrecognized tasks status constraint"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path, db := openStatusDB(t)
			if tt.schema != "" {
				if _, err := db.Exec(tt.schema); err != nil {
					t.Fatal(err)
				}
			}
			err := migrateLegacyTaskStatus(context.Background(), db, path)
			if tt.wantErr == "" {
				if err != nil {
					t.Errorf("migration error\n Recv: %v\n Want: <nil>", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("migration error\n Recv: %v\n Want: %q", err, tt.wantErr)
			}
			assertNoStatusBackup(t, path)
		})
	}
}

func TestMigrateLegacyTaskStatusRollsBack(t *testing.T) {
	const statusCheck = "CHECK(status IN ('todo','in_progress','done'))"
	tests := []struct {
		name    string
		setup   string
		wantErr string
		check   func(*testing.T, *sql.DB)
	}{
		{
			name:  "temporary name collision",
			setup: "CREATE TABLE tasks_status_rebuild(sentinel TEXT); INSERT INTO tasks_status_rebuild VALUES('untouched')",
			check: func(t *testing.T, db *sql.DB) {
				assertEqual(t, db, "SELECT sentinel FROM tasks_status_rebuild", "untouched")
			},
		},
		{
			name:    "preexisting foreign key violation",
			setup:   "PRAGMA foreign_keys=OFF; INSERT INTO task_comments(id,task_id,content) VALUES('orphan','missing','orphan'); PRAGMA foreign_keys=ON",
			wantErr: "foreign key violation",
			check:   func(t *testing.T, db *sql.DB) { assertSchemaContains(t, db, statusCheck) },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path, db := legacyStatusFixture(t, statusCheck)
			if _, err := db.Exec(tt.setup); err != nil {
				t.Fatal(err)
			}
			if err := migrateLegacyTaskStatus(context.Background(), db, path); err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("migration error\n Recv: %v\n Want: an error containing %q", err, tt.wantErr)
			}
			assertEqual(t, db, "SELECT title FROM tasks WHERE id='t1'", "kept title")
			tt.check(t, db)
			assertEqual(t, db, "SELECT count(*) FROM sqlite_master WHERE type='trigger' AND name='tasks_audit_update'", int64(1))
			assertEqual(t, db, "PRAGMA foreign_keys", int64(1))
		})
	}
}

func legacyStatusFixture(t *testing.T, check string) (string, *sql.DB) {
	t.Helper()
	path, db := openStatusDB(t)
	_, err := db.Exec(`CREATE TABLE projects(id TEXT PRIMARY KEY);
CREATE TABLE tasks(
 id TEXT PRIMARY KEY,
 project_id TEXT NOT NULL REFERENCES projects(id),
 title TEXT NOT NULL, status TEXT NOT NULL ` + check + `, /* retained table comment */
 extra TEXT DEFAULT 'unchanged'
);
CREATE TABLE task_comments(id TEXT PRIMARY KEY, task_id TEXT REFERENCES tasks(id) ON DELETE CASCADE, content TEXT);
CREATE TABLE task_history(id INTEGER PRIMARY KEY, task_id TEXT, detail TEXT);
CREATE TABLE external_rows(id INTEGER PRIMARY KEY, task_id TEXT REFERENCES tasks(id), marker TEXT);
CREATE TABLE task_audit(task_id TEXT, old_status TEXT, new_status TEXT);
CREATE INDEX tasks_title_idx ON tasks(title);
CREATE TRIGGER tasks_audit_update AFTER UPDATE OF status ON tasks BEGIN
 INSERT INTO task_audit VALUES(OLD.id,OLD.status,NEW.status);
END;
CREATE TRIGGER external_task_update AFTER UPDATE OF marker ON external_rows BEGIN
 UPDATE tasks SET title=NEW.marker WHERE id=NEW.task_id;
END;
CREATE VIEW task_title_view AS SELECT id,title AS task_title FROM tasks;
INSERT INTO projects VALUES('p1');
INSERT INTO tasks(rowid,id,project_id,title,status,extra) VALUES(55,'t1','p1','kept title','todo','unchanged');
INSERT INTO task_comments VALUES('c1','t1','kept comment');
INSERT INTO task_history VALUES(1,'t1','kept history');
INSERT INTO external_rows VALUES(1,'t1','kept external row');
PRAGMA user_version=91;`)
	if err != nil {
		db.Close()
		t.Fatal(err)
	}
	return path, db
}

func openStatusDB(t *testing.T) (string, *sql.DB) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "tasks.sqlite")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec("PRAGMA foreign_keys=ON"); err != nil {
		db.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return path, db
}

func assertNoStatusBackup(t *testing.T, path string) {
	t.Helper()
	backups, err := filepath.Glob(filepath.Join(filepath.Dir(path), ".task-status-backup-*"))
	if err != nil || len(backups) != 0 {
		t.Fatalf("unexpected backups %v: %v", backups, err)
	}
}

func assertEqual(t *testing.T, db *sql.DB, query string, want any) {
	t.Helper()
	var got any
	if err := db.QueryRow(query).Scan(&got); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	if got != want {
		t.Fatalf("%s = %#v, want %#v", query, got, want)
	}
}

func assertSchemaContains(t *testing.T, db *sql.DB, fragment string) {
	t.Helper()
	var ddl string
	if err := db.QueryRow("SELECT sql FROM sqlite_master WHERE type='table' AND name='tasks'").Scan(&ddl); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(ddl, fragment) || !strings.Contains(ddl, "retained table comment") {
		t.Fatalf("tasks schema did not retain expected SQL/comment: %s", ddl)
	}
}

func TestCreateTaskStatusBackupLeavesProtectedSnapshot(t *testing.T) {
	path, db := legacyStatusFixture(t, `CHECK(status IN ('todo','in_progress','done'))`)
	conn, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	backupDir, backupPath, err := createTaskStatusBackup(context.Background(), conn, path)
	if err != nil {
		t.Fatal(err)
	}
	if backupPath != filepath.Join(backupDir, "database.sqlite") {
		t.Fatalf("backup path %q is outside backup directory %q", backupPath, backupDir)
	}
	info, err := os.Stat(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatalf("backup mode %o, want 600", info.Mode().Perm())
	}
	dirInfo, err := os.Stat(backupDir)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && dirInfo.Mode().Perm() != 0700 {
		t.Fatalf("backup directory mode %o, want 700", dirInfo.Mode().Perm())
	}
	backup, err := sql.Open("sqlite", backupPath)
	if err != nil {
		t.Fatal(err)
	}
	defer backup.Close()
	assertEqual(t, backup, "SELECT title FROM tasks WHERE id='t1'", "kept title")
	assertSchemaContains(t, backup, `CHECK(status IN ('todo','in_progress','done'))`)
}

func TestTaskStatusBackupFailureLeavesOriginalSchemaAndRows(t *testing.T) {
	path, db := legacyStatusFixture(t, `CHECK(status IN ('todo','in_progress','done'))`)
	blockedParent := filepath.Join(t.TempDir(), "regular-file")
	if err := os.WriteFile(blockedParent, []byte("not a directory"), 0600); err != nil {
		t.Fatal(err)
	}
	blockedDBPath := filepath.Join(blockedParent, "tasks.sqlite")
	if err := migrateLegacyTaskStatus(context.Background(), db, blockedDBPath); err == nil || !strings.Contains(err.Error(), "create protected task status backup directory") {
		t.Fatalf("expected backup creation failure, got %v", err)
	}
	assertEqual(t, db, "SELECT title FROM tasks WHERE id='t1'", "kept title")
	assertSchemaContains(t, db, `CHECK(status IN ('todo','in_progress','done'))`)
	assertNoStatusBackup(t, path)
}
