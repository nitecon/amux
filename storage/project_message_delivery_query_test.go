package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/worker/identity/agent"
)

func TestProjectInboxRecipientsMatchOwnerMessageTimeAndConfirmation(t *testing.T) {
	ctx := context.Background()
	s := taskStore(t)
	actor := taskActor()
	now := time.Now().UTC()
	base := now.UnixMilli() - 10000
	reportProjectInboxNative(t, s, "tasks", *actor, "native:query-fences", 1, false, now)
	addThread := func(owner agent.Origin, created int64) string {
		t.Helper()
		id := uuid.NewString()
		encoded, err := json.Marshal(owner)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = s.db.ExecContext(ctx, `INSERT INTO amux_threads(id,project_ident,provider,owner_json,created_at) VALUES(?,?,?,?,?)`, id, "tasks", owner.Provider, string(encoded), created); err != nil {
			t.Fatal(err)
		}
		return id
	}
	other := *actor
	other.InstanceID = uuid.NewString()
	addThread(other, base)
	id := insertProjectMessageFixture(t, s, "tasks", "user", "fixture", false)
	if _, err := s.db.ExecContext(ctx, `UPDATE messages SET sent_at=?,event_at=? WHERE id=?`, base+5000, base+1500, id); err != nil {
		t.Fatal(err)
	}
	expect := func(want int) {
		t.Helper()
		rows, err := s.projectInboxRecipients(ctx, now.UnixMilli())
		if err != nil || len(rows) != want {
			t.Fatalf("recipients=%+v err=%v want %d", rows, err, want)
		}
	}
	// Same session with another instance cannot authorize this recipient.
	expect(0)
	oldest := addThread(*actor, base+1000)
	addThread(*actor, base+3000)
	// A message after either matching conversation is eligible; a newer
	// matching conversation must not hide the earlier one.
	expect(1)
	if _, err := s.db.ExecContext(ctx, `INSERT INTO agent_confirmations(agent_id,project_ident,message_id,confirmed_at) VALUES(?,?,?,?)`, actor.SessionID, "tasks", id, base+6000); err != nil {
		t.Fatal(err)
	}
	expect(0)
	if _, err := s.db.ExecContext(ctx, `DELETE FROM agent_confirmations WHERE agent_id=? AND project_ident=? AND message_id=?`, actor.SessionID, "tasks", id); err != nil {
		t.Fatal(err)
	}
	// event_at wins over the newer sent_at; the boundary itself is inclusive.
	if _, err := s.db.ExecContext(ctx, `UPDATE messages SET event_at=? WHERE id=?`, base+999, id); err != nil {
		t.Fatal(err)
	}
	expect(0)
	if _, err := s.db.ExecContext(ctx, `UPDATE messages SET event_at=? WHERE id=?`, base+1000, id); err != nil {
		t.Fatal(err)
	}
	expect(1)
	if _, err := s.db.ExecContext(ctx, `DELETE FROM amux_threads WHERE id=?`, oldest); err != nil {
		t.Fatal(err)
	}
	expect(0)
}

func BenchmarkProjectInboxRecipientsWithoutMatchingConversation(b *testing.B) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(b.TempDir(), "inbox.sqlite"))
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()
	if err := s.InsertProject(ctx, Project{Ident: "fixture", ChannelName: "fixture", Kind: "adhoc"}); err != nil {
		b.Fatal(err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		b.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO amux_presence_agents(project_ident,instance_id,session_id,provider,os,source,sequence,seen_at,busy,draft,auto_assign,state) VALUES('fixture','live-instance','live-session','codex','linux','bench',1,100,0,0,1,'idle')`); err != nil {
		b.Fatal(err)
	}
	for i := 0; i < 1000; i++ {
		id := fmt.Sprintf("thread-%d", i)
		if _, err := tx.ExecContext(ctx, `INSERT INTO amux_threads(id,project_ident,provider,owner_json,created_at) VALUES(?,'fixture','codex',?,0)`, id, `{"session_id":"another-session","instance_id":"another-instance"}`); err != nil {
			b.Fatal(err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO messages(project_ident,source,content,sent_at) VALUES('fixture','user','fixture',100)`); err != nil {
			b.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rows, err := s.projectInboxRecipients(ctx, 100)
		if err != nil || len(rows) != 0 {
			b.Fatalf("recipients=%d err=%v", len(rows), err)
		}
	}
}
