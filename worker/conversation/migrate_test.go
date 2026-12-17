package conversation

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
)

func TestCutoverDryRunRollbackVerificationAndRestart(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "gateway.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(`CREATE TABLE tasks(id TEXT PRIMARY KEY, project_ident TEXT);
 CREATE TABLE amux_agents(id TEXT PRIMARY KEY, project_ident TEXT,provider TEXT);
 CREATE TABLE amux_agent_sessions(agent_id TEXT,project_ident TEXT,session_id TEXT);
 CREATE TABLE amux_threads(id TEXT PRIMARY KEY,project_ident TEXT,task_id TEXT,provider TEXT,owner_json TEXT,created_at INTEGER,principal TEXT);
 CREATE TABLE amux_thread_events(conversation_id TEXT,sequence INTEGER,event_id TEXT,event_json TEXT,created_at INTEGER,instance_id TEXT,author_json TEXT,PRIMARY KEY(conversation_id,sequence),UNIQUE(conversation_id,event_id));
 CREATE TABLE amux_conversations(id TEXT PRIMARY KEY,project_ident TEXT,task_id TEXT,provider TEXT,owner_json TEXT,created_at INTEGER,principal TEXT);
 CREATE TABLE amux_conversation_events(conversation_id TEXT,sequence INTEGER,event_id TEXT,event_json TEXT,created_at INTEGER,instance_id TEXT);`)
	if err != nil {
		t.Fatal(err)
	}
	task := uuid.NewString()
	first := uuid.NewString()
	second := uuid.NewString()
	eventID := uuid.NewString()
	if _, err = db.Exec("INSERT INTO tasks VALUES(?,'project')", task); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{first, second} {
		if _, err = db.Exec("INSERT INTO amux_conversations VALUES(?,'project',?,'codex','{}',0,'')", id, task); err != nil {
			t.Fatal(err)
		}
	}
	add := func(id string, seq int, at int64, text string) {
		t.Helper()
		event, _ := json.Marshal(map[string]string{"kind": "text", "text": text})
		key := eventID
		if seq > 1 {
			key = uuid.NewString()
		}
		if _, err := db.Exec("INSERT INTO amux_conversation_events VALUES(?,?,?,?,?,'')", id, seq, key, string(event), at); err != nil {
			t.Fatal(err)
		}
	}
	add(first, 1, 20, "first")
	add(first, 2, 5, "second")
	add(second, 1, 10, "initial")
	root := t.TempDir()
	file := filepath.Join(root, "extra.md")
	local := legacyThread{ID: uuid.NewString(), Task: task, Project: "project", Provider: "claude"}
	record := func(v any) string {
		data, _ := json.Marshal(v)
		return "<!-- amux:" + base64.RawStdEncoding.EncodeToString(data) + " -->\n"
	}
	data := record(struct{ Info legacyThread }{local}) + record(legacyEvent{ID: uuid.NewString(), Thread: local.ID, Sequence: 1, Created: 30, Event: json.RawMessage(`{"kind":"tool","text":"local"}`)})
	if err = os.WriteFile(file, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	counts := func(table string, want int) {
		t.Helper()
		var n int
		if err := db.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n); err != nil || n != want {
			t.Fatalf("%s: count %d, want %d: %v", table, n, want, err)
		}
	}
	if err = migrate(ctx, path, "", "", []string{root}, false, io.Discard); err != nil {
		t.Fatal(err)
	}
	counts("amux_conversations", 2)
	counts("amux_threads", 0)
	if _, err = db.Exec(`CREATE TRIGGER fail_verification AFTER INSERT ON amux_thread_events BEGIN UPDATE amux_thread_events SET event_json='{}' WHERE conversation_id=NEW.conversation_id AND sequence=NEW.sequence; END`); err != nil {
		t.Fatal(err)
	}
	if err = migrate(ctx, path, "", "", []string{root}, true, io.Discard); err == nil {
		t.Fatal("corrupt destination passed verification")
	}
	counts("amux_conversations", 2)
	counts("amux_threads", 0)
	if _, err = os.Stat(file); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("DROP TRIGGER fail_verification"); err != nil {
		t.Fatal(err)
	}
	if err = migrate(ctx, path, "", "", []string{root}, true, io.Discard); err != nil {
		t.Fatal(err)
	}
	counts("amux_conversations", 0)
	counts("amux_thread_events", 4)
	counts("amux_threads", 1)
	if _, err = os.Stat(file); !os.IsNotExist(err) {
		t.Fatal("verified local archive was not retired", err)
	}
	rows, err := db.Query("SELECT json_extract(event_json,'$.text') FROM amux_thread_events WHERE conversation_id=? ORDER BY sequence", task)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"initial", "first", "second", "local"} {
		var got string
		if !rows.Next() || rows.Scan(&got) != nil || got != want {
			t.Fatalf("entry %q, want %q", got, want)
		}
	}
	rows.Close()
	if err = migrate(ctx, path, "", "", []string{root}, true, io.Discard); err != nil {
		t.Fatal(err)
	}
	counts("amux_thread_events", 4)
}

func TestStandaloneMappingKeepsProjectAndEnrolledPrincipal(t *testing.T) {
	ctx := t.Context()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(`CREATE TABLE amux_agents(id TEXT PRIMARY KEY, project_ident TEXT,provider TEXT,machine_id TEXT);
CREATE TABLE amux_agent_sessions(project_ident TEXT,session_id TEXT,agent_id TEXT);`)
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.NewString()
	if _, err = db.Exec("INSERT INTO amux_agents VALUES(?,'example','codex','node1')", id); err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	source := &legacyThread{ID: uuid.NewString(), Project: "example", Provider: "codex"}
	threads := map[string]*legacyThread{source.ID: source}
	if _, err = planImport(ctx, tx, threads, nil); err == nil {
		t.Fatal("unmapped standalone accepted")
	}
	mappings := map[string]standaloneMapping{source.ID: {AgentID: id, Principal: "another-node"}}
	if _, err = planImport(ctx, tx, threads, mappings); err == nil {
		t.Fatal("foreign enrolled principal accepted")
	}
	mappings[source.ID] = standaloneMapping{AgentID: id}
	plan, err := planImport(ctx, tx, threads, mappings)
	if err != nil || len(plan) != 1 || plan[0].ID != id || plan[0].Principal != "node1" {
		t.Fatalf("mapped destination: %+v %v", plan, err)
	}
	source.Project = "other"
	if _, err = planImport(ctx, tx, threads, mappings); err == nil {
		t.Fatal("standalone moved across projects")
	}
	source.Project = "example"
	other := *source
	other.ID = uuid.NewString()
	threads[other.ID] = &other
	mappings[other.ID] = standaloneMapping{AgentID: id}
	if _, err = planImport(ctx, tx, threads, mappings); err == nil {
		t.Fatal("distinct standalone conversations merged")
	}
}

func TestWorkerArchiveMatchesAcrossGatewayHandoff(t *testing.T) {
	id := uuid.NewString()
	source := legacyThread{ID: id, Task: uuid.NewString(), Provider: "codex", Project: "project"}
	local := source
	event := func(kind string, sequence int64) legacyEvent {
		raw, err := json.Marshal(map[string]string{"kind": kind})
		if err != nil {
			t.Fatal(err)
		}
		return legacyEvent{ID: uuid.NewString(), Thread: id, Sequence: sequence, Event: raw}
	}
	source.Events = []legacyEvent{event("text", 1), event("owner_handoff", 2), event("turn_completed", 3)}
	local.Events = []legacyEvent{event("text", 1), event("turn_completed", 2), event("closed", 3)}
	got, err := combineMirror(source, local)
	if err != nil || len(got.Events) != 4 {
		t.Fatalf("mirror import: %+v %v", got.Events, err)
	}
	for i, want := range []string{source.Events[0].ID, source.Events[1].ID, source.Events[2].ID, local.Events[2].ID} {
		if got.Events[i].ID != want || got.Events[i].Sequence != int64(i+1) {
			t.Fatalf("entry %d: %+v", i, got.Events[i])
		}
	}
	local.Events[1] = event("tool_call", 2)
	if _, err = combineMirror(source, local); err == nil {
		t.Fatal("divergent worker archive accepted")
	}
}

func TestWorkerJournalMustDrainBeforeImport(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "worker journal.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("CREATE TABLE amux_worker_outbox(id INTEGER); INSERT INTO amux_worker_outbox VALUES(1)"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := checkWorkerJournals(ctx, []string{path}, io.Discard); err == nil {
			t.Fatal("accepted a journal with undelivered work")
		}
	}
	if _, err := db.Exec("DELETE FROM amux_worker_outbox"); err != nil {
		t.Fatal(err)
	}
	if err := checkWorkerJournals(ctx, []string{path}, io.Discard); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(t.TempDir(), "missing.db")
	if err := checkWorkerJournals(ctx, []string{path, missing}, io.Discard); err == nil {
		t.Fatal("accepted an unreadable journal")
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("missing journal was created: %v", err)
	}
}
