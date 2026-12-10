package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"reflect"
	"testing"
)

func TestCodeIndexSnapshotsAreAtomicAndIsolated(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "index.db")
	store, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	for _, project := range []string{"one", "two"} {
		if err := store.InsertProject(ctx, Project{Ident: project, ChannelName: project, Kind: "adhoc"}); err != nil {
			t.Fatal(err)
		}
	}
	original := CodeIndex{ProjectIdent: "one", OwnerScope: "machine:a", CheckoutID: "checkout-a", Repository: "repo", Revision: "commit-a", ContentFingerprint: "fingerprint-a", ParserVersion: "parser-1", Files: []CodeIndexFile{
		{Path: "a.go", ContentHash: "hash-a", Language: "go", Symbols: json.RawMessage(`[ {"name":"A"} ]`), Relationships: json.RawMessage(`[{"kind":"calls","target":"B"}]`)},
		{Path: "b.go", ContentHash: "hash-b", Language: "go", Symbols: json.RawMessage(`[]`)},
	}}
	sibling := CodeIndex{ProjectIdent: "one", OwnerScope: "machine:a", CheckoutID: "checkout-b", Repository: "repo", Revision: "commit-b", ContentFingerprint: "fingerprint-b", ParserVersion: "parser-1", Files: []CodeIndexFile{{Path: "a.go", ContentHash: "hash-c", Language: "go", Symbols: json.RawMessage(`[ {"name":"B"} ]`), Relationships: json.RawMessage(`[]`)}}}
	other := original
	other.ProjectIdent = "two"
	other.Revision = "other-project"
	otherScope := original
	otherScope.OwnerScope = "machine:b"
	otherScope.Revision = "commit-machine-b"
	otherScope.ContentFingerprint = "fingerprint-machine-b"
	otherScope.Files = []CodeIndexFile{{Path: "a.go", ContentHash: "hash-machine-b", Language: "go", Symbols: json.RawMessage(`[{"name":"MachineB"}]`), Relationships: json.RawMessage(`[{"kind":"imports","target":"C"}]`)}}
	for _, index := range []CodeIndex{original, sibling, other, otherScope} {
		if err := store.SaveCodeIndex(ctx, index); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	assertIndex := func(want CodeIndex) {
		t.Helper()
		got, err := store.CodeIndex(ctx, CodeIndexKey{ProjectIdent: want.ProjectIdent, OwnerScope: want.OwnerScope, CheckoutID: want.CheckoutID})
		if err != nil || !reflect.DeepEqual(got, &want) {
			t.Fatalf("index = %+v, want %+v, err = %v", got, want, err)
		}
	}
	assertIndex(original)
	assertIndex(sibling)
	assertIndex(other)
	assertIndex(otherScope)
	replacement := original
	replacement.Revision, replacement.ContentFingerprint, replacement.ParserVersion = "commit-new", "fingerprint-new", "parser-2"
	replacement.Files = []CodeIndexFile{{Path: "new.go", ContentHash: "hash-new", Language: "go", Symbols: json.RawMessage(`[1]`), Relationships: json.RawMessage(`[{"kind":"inherits","target":"Base"}]`)}}
	if err := store.SaveCodeIndex(ctx, replacement); err != nil {
		t.Fatal(err)
	}
	assertIndex(replacement)
	assertIndex(sibling)
	assertIndex(other)
	assertIndex(otherScope)
	invalid := replacement
	invalid.Revision = "failed-transaction"
	invalid.Files = append(append([]CodeIndexFile(nil), replacement.Files...), replacement.Files[0])
	if err := store.SaveCodeIndex(ctx, invalid); err == nil {
		t.Fatal("duplicate paths accepted")
	}
	assertIndex(replacement)
	nonexistent := replacement
	nonexistent.ProjectIdent = "missing"
	if err := store.SaveCodeIndex(ctx, nonexistent); err == nil {
		t.Fatal("index accepted nonexistent project")
	}
	if err := store.DeleteCodeIndex(ctx, CodeIndexKey{ProjectIdent: original.ProjectIdent, OwnerScope: original.OwnerScope, CheckoutID: original.CheckoutID}); err != nil {
		t.Fatal(err)
	}
	if got, err := store.CodeIndex(ctx, CodeIndexKey{ProjectIdent: original.ProjectIdent, OwnerScope: original.OwnerScope, CheckoutID: original.CheckoutID}); err != nil || got != nil {
		t.Fatalf("deleted index = %+v, %v", got, err)
	}
	assertIndex(sibling)
	assertIndex(other)
	assertIndex(otherScope)
	var count int
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM code_index_files WHERE project_ident=? AND owner_scope=? AND checkout_id=?`, original.ProjectIdent, original.OwnerScope, original.CheckoutID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("orphan files = %d, %v", count, err)
	}
	if err := store.DeleteCodeIndex(ctx, CodeIndexKey{ProjectIdent: original.ProjectIdent, OwnerScope: original.OwnerScope, CheckoutID: original.CheckoutID}); err != nil {
		t.Fatal(err)
	}
}

func TestCodeIndexRelationshipsMigrationPreservesVersion51Snapshots(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "migration.db")
	store, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.InsertProject(ctx, Project{Ident: "project", ChannelName: "project", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	before := []CodeIndex{
		{ProjectIdent: "project", OwnerScope: "machine:a", CheckoutID: "checkout", Repository: "repo", Revision: "revision", ContentFingerprint: "fingerprint", ParserVersion: "parser", Files: []CodeIndexFile{{Path: "a.go", ContentHash: "hash", Language: "Go", ModifiedAt: 42, Symbols: json.RawMessage(`[{"name":"Alpha"}]`)}}},
		{ProjectIdent: "project", OwnerScope: "machine:b", CheckoutID: "checkout", Repository: "repo", Revision: "other-revision", ContentFingerprint: "other-fingerprint", ParserVersion: "other-parser", Files: []CodeIndexFile{{Path: "b.go", ContentHash: "other-hash", Language: "Go", ModifiedAt: 43, Symbols: json.RawMessage(`[]`)}}},
	}
	for _, index := range before {
		if err := store.SaveCodeIndex(ctx, index); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	// Recreate the migration-51 table shape without altering its existing rows.
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.ExecContext(ctx, `ALTER TABLE code_index_files DROP COLUMN relationships; DELETE FROM amux_go_migrations WHERE version=52`); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for pass := 0; pass < 2; pass++ {
		store, err = Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range before {
			got, err := store.CodeIndex(ctx, CodeIndexKey{ProjectIdent: want.ProjectIdent, OwnerScope: want.OwnerScope, CheckoutID: want.CheckoutID})
			if err != nil || !reflect.DeepEqual(got, &want) {
				t.Fatalf("pass %d got=%+v want=%+v err=%v", pass, got, want, err)
			}
			if got.Files[0].Relationships != nil {
				t.Fatalf("pass %d existing row relationships should be nil: %q", pass, got.Files[0].Relationships)
			}
		}
		var count int
		if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM amux_go_migrations WHERE version=?`, codeIndexRelationshipsMigration).Scan(&count); err != nil || count != 1 {
			t.Fatalf("pass %d migration count=%d err=%v", pass, count, err)
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
