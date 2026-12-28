package storage

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/auth"
	"github.com/nitecon/amux/worker/identity/agent"
)

func enrolledOrigin() agent.Origin {
	return agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "codex", OS: "linux"}
}

func TestEnrolledAgentIdentityAndAttributionSurviveJournalReplacement(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "gateway.db")
	store, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	if err := store.InsertProject(ctx, Project{Ident: "team", Kind: "adhoc", ChannelName: "internal"}); err != nil {
		t.Fatal(err)
	}
	machine := uuid.NewString()
	enrolled := auth.WithEnrolledMachine(ctx, machine)
	otherMachine := auth.WithEnrolledMachine(ctx, uuid.NewString())
	now := time.Now().UTC()
	register := func(ctx context.Context, origin agent.Origin, slot int, at time.Time) (RegisteredTarget, error) {
		forgedName := "client-selected name"
		return store.RegisterTarget(ctx, "team", TargetRegistration{
			Origin: origin, Generation: origin.InstanceID, DisplayName: &forgedName, Slot: &slot,
		}, at)
	}
	first, second := enrolledOrigin(), enrolledOrigin()
	one, err := register(enrolled, first, 1, now)
	if err != nil || one.Agent == nil || one.Agent.MachineID != machine || one.Agent.Slot != 1 || one.Agent.DisplayName == "client-selected name" {
		t.Fatalf("slot 1 identity: %+v, %v", one, err)
	}
	two, err := register(enrolled, second, 2, now)
	if err != nil || two.Agent == nil || two.Agent.ID == one.Agent.ID || two.Agent.Chat {
		t.Fatalf("slot 2 identity: %+v, %v", two, err)
	}
	if _, err := register(otherMachine, first, 1, now); !errors.Is(err, ErrTargetBinding) {
		t.Fatalf("foreign enrollment claimed an existing execution: %v", err)
	}
	if err := store.InsertProject(ctx, Project{Ident: "other", Kind: "adhoc", ChannelName: "internal"}); err != nil {
		t.Fatal(err)
	}
	foreignTask, err := store.InsertTask(ctx, TaskInsert{Project: "other", Title: "Another project", Reporter: "user"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.TransitionTask(enrolled, "other", foreignTask.ID, "in_progress", &first); !errors.Is(err, ErrTaskOwnership) {
		t.Fatalf("hosted agent claimed outside its registered project: %v", err)
	}
	if _, err := store.InsertTask(enrolled, TaskInsert{Project: "other", Title: "Foreign assignment", Reporter: "agent"}, &first); !errors.Is(err, ErrTaskOwnership) {
		t.Fatalf("hosted agent created owned work outside its registered project: %v", err)
	}
	if _, err := store.AdoptWorkerTask(otherMachine, "team", "", &first, nil, ""); !errors.Is(err, ErrTaskOwnership) {
		t.Fatalf("foreign enrollment adopted another machine's worker: %v", err)
	}
	unknown := enrolledOrigin()
	if _, err := store.RegisterTarget(enrolled, "team", TargetRegistration{Origin: unknown, Generation: unknown.InstanceID}, now); !errors.Is(err, ErrTargetInput) {
		t.Fatalf("enrolled target registered without a slot: %v", err)
	}
	task, err := store.InsertTask(enrolled, TaskInsert{Project: "team", Title: "authored entry", Reporter: "agent"}, &first)
	if err != nil {
		t.Fatal(err)
	}
	delegated, err := store.DelegateTask(enrolled, TaskDelegationInput{SourceProject: "team", TargetProject: "other", Title: "Run on a different project", ParentID: &task.ID}, &first)
	if err != nil {
		t.Fatal(err)
	}
	if delegated.TargetTask.ProjectIdent != "other" || delegated.TargetTask.ID == task.ID || delegated.TargetTask.ID == delegated.SourceTask.ID || delegated.TargetTask.OwnerOrigin != nil {
		t.Fatalf("invalid cross-project target: %+v", delegated.TargetTask)
	}
	if _, err := store.DelegateTask(enrolled, TaskDelegationInput{SourceProject: "other", TargetProject: "team", Title: "foreign source", ParentID: &foreignTask.ID}, &first); !errors.Is(err, ErrTaskOwnership) {
		t.Fatalf("agent delegated from a foreign source: %v", err)
	}
	comment, err := store.AddTaskComment(enrolled, "team", task.ID, "forged author", "agent", "preserve authorship", nil, &first)
	if err != nil || comment.Attribution == nil || comment.Attribution.AgentID != one.Agent.ID || comment.Author != one.Agent.DisplayName || comment.Attribution.Origin != first {
		t.Fatalf("initial attribution: %+v, %v", comment, err)
	}
	if _, err := store.AddTaskComment(otherMachine, "team", task.ID, "", "agent", "foreign write", nil, &first); !errors.Is(err, ErrTaskOwnership) {
		t.Fatalf("foreign machine wrote as the first agent: %v", err)
	}
	wrongInstance := first
	wrongInstance.InstanceID = uuid.NewString()
	if _, err := store.AddTaskComment(enrolled, "team", task.ID, "", "agent", "incorrect execution", nil, &wrongInstance); !errors.Is(err, ErrTaskOwnership) {
		t.Fatalf("unregistered instance wrote as the first agent: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	// A slot is capacity. Its next session is a new task agent, and the earlier
	// one keeps its identity for the task it still serves.
	replacement := enrolledOrigin()
	after, err := register(enrolled, replacement, 1, now.Add(time.Second))
	if err != nil || after.Agent == nil || after.Agent.ID == one.Agent.ID || after.Agent.Slot != 1 || after.Agent.Chat {
		t.Fatalf("new slot session reused a task agent: %+v, %v", after, err)
	}
	again, err := register(enrolled, first, 2, now.Add(2*time.Second))
	if err != nil || again.Agent == nil || again.Agent.ID != one.Agent.ID || again.Agent.DisplayName != one.Agent.DisplayName || again.Agent.Slot != 2 {
		t.Fatalf("task agent changed identity on another slot: %+v, %v", again, err)
	}
	active, err := store.ActiveAgentExecution(ctx, "team", one.Agent.ID, now.Add(2*time.Second))
	if err != nil || active == nil || active.Origin != first {
		t.Fatalf("active task agent execution: %+v, %v", active, err)
	}
	// The chat agent is one identity per machine, project and provider. A new
	// session keeps it and retires the previous session.
	registerChat := func(origin agent.Origin, at time.Time) (RegisteredTarget, error) {
		slot := 0
		return store.RegisterTarget(enrolled, "team", TargetRegistration{Origin: origin, Generation: origin.InstanceID, Slot: &slot, Chat: true}, at)
	}
	chatSession, nextChatSession := enrolledOrigin(), enrolledOrigin()
	chat, err := registerChat(chatSession, now.Add(3*time.Second))
	if err != nil || chat.Agent == nil || !chat.Agent.Chat || chat.Agent.ID == one.Agent.ID {
		t.Fatalf("chat agent identity: %+v, %v", chat, err)
	}
	nextChat, err := registerChat(nextChatSession, now.Add(4*time.Second))
	if err != nil || nextChat.Agent == nil || *nextChat.Agent != *chat.Agent {
		t.Fatalf("new chat session received a different identity: %+v, %v", nextChat, err)
	}
	if _, err := registerChat(chatSession, now.Add(5*time.Second)); !errors.Is(err, ErrAgentSessionRetired) {
		t.Fatalf("old chat session reclaimed the chat agent: %v", err)
	}
	if _, err := registerChat(first, now.Add(5*time.Second)); !errors.Is(err, ErrTargetBinding) {
		t.Fatalf("task agent session registered as the chat agent: %v", err)
	}
	if _, err := register(enrolled, nextChatSession, 1, now.Add(5*time.Second)); !errors.Is(err, ErrTargetBinding) {
		t.Fatalf("chat session registered as a task agent: %v", err)
	}
	if _, err := store.AddTaskComment(enrolled, "team", task.ID, "", "agent", "stale write", nil, &chatSession); !errors.Is(err, ErrTaskOwnership) {
		t.Fatalf("retired chat session wrote after replacement: %v", err)
	}
	if task.OwnerOrigin != nil {
		t.Fatalf("task created by an amux agent was reserved to it: %+v", task.OwnerOrigin)
	}
	if _, err := store.TransitionTask(enrolled, "team", task.ID, "in_progress", &nextChatSession); !errors.Is(err, ErrTaskConflict) {
		t.Fatalf("chat agent claimed a task: %v", err)
	}
	if _, err := store.AssignTaskFromUser(ctx, "team", task.ID, nextChat.Target, now.Add(5*time.Second)); !errors.Is(err, ErrTaskConflict) {
		t.Fatalf("task assigned to a chat agent: %v", err)
	}
	if identity, err := store.AgentByID(ctx, "other", one.Agent.ID); err != nil || identity != nil {
		t.Fatalf("agent escaped its project scope: %+v, %v", identity, err)
	}
	if _, err := store.AssignTaskFromUser(ctx, "team", task.ID, two.Target, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AddTaskComment(enrolled, "team", task.ID, "", "agent", "next owner", nil, &second); err != nil {
		t.Fatalf("a new slot 1 session fenced slot 2: %v", err)
	}
	if _, err := store.db.ExecContext(ctx, "UPDATE amux_agents SET display_name='renamed' WHERE id=?", one.Agent.ID); err != nil {
		t.Fatal(err)
	}
	detail, err := store.Task(ctx, "team", task.ID)
	if err != nil || len(detail.Comments) != 3 || detail.Comments[0].Attribution == nil || *detail.Comments[0].Attribution != *comment.Attribution || detail.Comments[2].Attribution == nil || detail.Comments[2].Attribution.AgentID != two.Agent.ID {
		t.Fatalf("authorship changed after replacement or rename: %+v, %v", detail, err)
	}
	events, err := store.TaskEvents(ctx, EventQuery{TaskID: &task.ID})
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range events {
		if event.Kind == "task_created" {
			if event.Attribution == nil || *event.Attribution != *comment.Attribution {
				t.Fatalf("action history changed after rename: %+v", event)
			}
			return
		}
	}
	t.Fatal("missing attributed task creation event")
}

func TestTaskAgentCutoverKeepsOneChatAgentAndRequeuesSlotWork(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "gateway.db")
	store, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.InsertProject(ctx, Project{Ident: "team", Kind: "adhoc", ChannelName: "internal"}); err != nil {
		t.Fatal(err)
	}
	slotOne, slotTwo, otherProvider, external := enrolledOrigin(), enrolledOrigin(), enrolledOrigin(), enrolledOrigin()
	otherProvider.Provider = "claude"
	insert := func(title string) *Task {
		t.Helper()
		task, err := store.InsertTask(ctx, TaskInsert{Project: "team", Title: title, Reporter: "user"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	own := func(task *Task, owner agent.Origin) {
		t.Helper()
		encoded, _ := json.Marshal(owner)
		if _, err := store.db.ExecContext(ctx, "UPDATE tasks SET status='in_progress',owner_agent_id=?,owner_origin_json=?,started_at=1 WHERE id=?", owner.SessionID, string(encoded), task.ID); err != nil {
			t.Fatal(err)
		}
	}
	slotTask, routedTask, externalTask := insert("Owned by a slot session"), insert("Routed to a slot session"), insert("Owned by an external execution")
	own(slotTask, slotOne)
	own(externalTask, external)
	route, _ := json.Marshal(TaskRouting{Mode: "session", Target: &RegisteredTargetIdentity{Origin: slotTwo, Generation: slotTwo.InstanceID}})
	if _, err := store.db.ExecContext(ctx, "UPDATE tasks SET routing_json=? WHERE id=?", string(route), routedTask.ID); err != nil {
		t.Fatal(err)
	}
	const first, second, third = "11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222", "33333333-3333-4333-8333-333333333333"
	if _, err := store.db.ExecContext(ctx, `DROP INDEX amux_agents_chat;
 DROP TRIGGER amux_task_event_attribution; DROP TRIGGER amux_task_comment_attribution;
 DROP TABLE amux_agent_sessions; DROP TABLE amux_agents;
 CREATE TABLE amux_agents (
 id TEXT PRIMARY KEY, display_name TEXT NOT NULL,
 machine_id TEXT NOT NULL, project_ident TEXT NOT NULL REFERENCES projects(ident) ON DELETE CASCADE,
 provider TEXT NOT NULL, slot INTEGER NOT NULL CHECK(slot BETWEEN 0 AND 32), active_session_id TEXT,
 UNIQUE(machine_id,project_ident,provider,slot));
 CREATE TABLE amux_agent_sessions (
 project_ident TEXT NOT NULL REFERENCES projects(ident) ON DELETE CASCADE,
 session_id TEXT NOT NULL, agent_id TEXT NOT NULL REFERENCES amux_agents(id) ON DELETE CASCADE,
 PRIMARY KEY(project_ident,session_id), UNIQUE(session_id));
 DELETE FROM amux_go_migrations WHERE version=?;`, taskAgentsMigration); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		id, name, provider string
		slot               int
		session            agent.Origin
	}{
		{first, "Ada Lovelace - Codex (1)", "codex", 1, slotOne},
		{second, "Alan Kay - Codex (2)", "codex", 2, slotTwo},
		{third, "Grace Hopper - Claude (2)", "claude", 2, otherProvider},
	} {
		owner, _ := json.Marshal(row.session)
		for _, statement := range []struct {
			query string
			args  []any
		}{
			{"INSERT INTO amux_agents(id,display_name,machine_id,project_ident,provider,slot,active_session_id) VALUES(?,?,'machine','team',?,?,?)", []any{row.id, row.name, row.provider, row.slot, row.session.SessionID}},
			{"INSERT INTO amux_agent_sessions(project_ident,session_id,agent_id) VALUES('team',?,?)", []any{row.session.SessionID, row.id}},
			{"INSERT INTO amux_threads(id,project_ident,provider,owner_json,created_at) VALUES(?,'team',?,?,1)", []any{row.id, row.provider, string(owner)}},
			{"INSERT INTO amux_fleet_threads(conversation_id,project_ident,session_id,principal,hostname) VALUES(?,'team',?,'machine','host')", []any{row.id, row.session.SessionID}},
		} {
			if _, err := store.db.ExecContext(ctx, statement.query, statement.args...); err != nil {
				t.Fatalf("%s: %v", statement.query, err)
			}
		}
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	for range 2 { // The second open must leave the separated identities alone.
		store, err = Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		tests := []struct {
			name  string
			query string
			want  string
		}{
			{name: "lowest slot becomes the chat agent", query: "SELECT display_name||'/'||slot||'/'||chat FROM amux_agents WHERE id='" + first + "'", want: "Ada Lovelace - Codex (1)/0/1"},
			{name: "each provider keeps a chat agent", query: "SELECT display_name||'/'||slot||'/'||chat FROM amux_agents WHERE id='" + third + "'", want: "Grace Hopper - Claude (2)/0/1"},
			{name: "other slot identities are removed", query: "SELECT COUNT(*) FROM amux_agents", want: "2"},
			{name: "slot sessions are forgotten", query: "SELECT COUNT(*) FROM amux_agent_sessions", want: "0"},
			{name: "removed agents lose their chats", query: "SELECT group_concat(conversation_id) FROM (SELECT conversation_id FROM amux_fleet_threads ORDER BY conversation_id)", want: first + "," + third},
			{name: "slot work is requeued", query: "SELECT status||'/'||COALESCE(owner_origin_json,'none')||'/'||json_extract(routing_json,'$.mode') FROM tasks WHERE id='" + slotTask.ID + "'", want: "todo/none/auto"},
			{name: "requeue is explained once", query: "SELECT COUNT(*) FROM task_comments WHERE task_id='" + slotTask.ID + "' AND author='amux'", want: "1"},
			{name: "slot routing returns to the queue", query: "SELECT json_extract(routing_json,'$.mode') FROM tasks WHERE id='" + routedTask.ID + "'", want: "auto"},
			{name: "external work keeps its owner", query: "SELECT status||'/'||owner_agent_id FROM tasks WHERE id='" + externalTask.ID + "'", want: "in_progress/" + external.SessionID},
			{name: "cutover is recorded", query: "SELECT COUNT(*) FROM amux_go_migrations WHERE version=59", want: "1"},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				var got string
				if err := store.db.QueryRowContext(ctx, tt.query).Scan(&got); err != nil {
					t.Fatal(err)
				}
				if got != tt.want {
					t.Errorf("%s\n Recv: %#v\n Want %#v", tt.query, got, tt.want)
				}
			})
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
