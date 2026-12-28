package storage

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
)

func TestOpenLeavesLegacyConversationUnimported(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "legacy.db")
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.InsertProject(ctx, fixtureProject("tasks")); err != nil {
		t.Fatal(err)
	}
	task := makeTask(t, s, nil)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	legacy := uuid.NewString()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `CREATE TABLE amux_conversations(id TEXT PRIMARY KEY, project_ident TEXT, task_id TEXT NOT NULL);
 INSERT INTO amux_conversations(id,project_ident,task_id) VALUES(?,?,?)`, legacy, "tasks", task.ID); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.Conversation(ctx, "tasks", legacy); !errors.Is(err, ErrConversationNotFound) {
		t.Fatalf("legacy thread got an application lookup: %v", err)
	}
	primary, err := s.CreateConversation(ctx, "tasks", task.ID, taskActor())
	if err != nil || primary.ID != task.ID || primary.Watermark != 0 {
		t.Fatalf("new primary thread %+v %v", primary, err)
	}
	var retained int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM amux_conversations WHERE id=?", legacy).Scan(&retained); err != nil || retained != 1 {
		t.Fatalf("legacy conversation row was not preserved: %d %v", retained, err)
	}
}
