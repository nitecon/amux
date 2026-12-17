package storage

import (
	"context"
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
	if err != nil || two.Agent == nil || two.Agent.ID == one.Agent.ID || two.Agent.DisplayName == one.Agent.DisplayName {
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
	replacement := enrolledOrigin()
	after, err := register(enrolled, replacement, 1, now.Add(time.Second))
	if err != nil || after.Agent == nil || *after.Agent != *one.Agent {
		t.Fatalf("new journal received a different durable identity: %+v, %v", after, err)
	}
	if _, err := register(enrolled, first, 1, now.Add(2*time.Second)); !errors.Is(err, ErrAgentSessionRetired) {
		t.Fatalf("old execution reclaimed the stable slot: %v", err)
	}
	if _, err := store.AddTaskComment(enrolled, "team", task.ID, "", "agent", "stale write", nil, &first); !errors.Is(err, ErrTaskOwnership) {
		t.Fatalf("retired session wrote after replacement: %v", err)
	}
	active, err := store.ActiveAgentExecution(ctx, "team", one.Agent.ID, now.Add(time.Second))
	if err != nil || active == nil || active.Origin != replacement {
		t.Fatalf("active slot 1 execution: %+v, %v", active, err)
	}
	if identity, err := store.AgentByID(ctx, "other", one.Agent.ID); err != nil || identity != nil {
		t.Fatalf("agent escaped its project scope: %+v, %v", identity, err)
	}
	if _, err := store.AssignTaskFromUser(ctx, "team", task.ID, two.Target, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AddTaskComment(enrolled, "team", task.ID, "", "agent", "next owner", nil, &second); err != nil {
		t.Fatalf("replacing slot 1 fenced slot 2: %v", err)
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
