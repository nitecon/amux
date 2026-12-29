package storage

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/worker/identity/agent"
)

func migrateTestAssignmentAdoption(t *testing.T, s *Store) {
	t.Helper()
	tx, err := s.db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = migrateAssignmentAdoption(context.Background(), tx); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func ownedInProgressTask(t *testing.T, s *Store, actor *agent.Origin) *Task {
	t.Helper()
	task := makeTask(t, s, actor)
	if _, err := s.TransitionTask(context.Background(), "tasks", task.ID, "in_progress", actor); err != nil {
		t.Fatal(err)
	}
	task, err := readTask(context.Background(), s.db, "tasks", task.ID)
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func TestAdoptWorkerAssignmentIsDurableAndIdempotent(t *testing.T) {
	ctx := context.Background()
	s := taskStore(t)
	migrateTestAssignmentAdoption(t, s)
	actor := taskActor()
	task := ownedInProgressTask(t, s, actor)
	if _, err := s.db.ExecContext(ctx, "UPDATE tasks SET description=?,details=? WHERE id=?", "Task description", "Task details", task.ID); err != nil {
		t.Fatal(err)
	}
	task, err := readTask(ctx, s.db, "tasks", task.ID)
	if err != nil {
		t.Fatal(err)
	}
	first, err := s.AdoptWorkerAssignment(ctx, " TASKS ", actor)
	if err != nil || first == nil {
		t.Fatalf("adopt: %+v %v", first, err)
	}
	if first.Task.ID != task.ID || first.Conversation.TaskID != task.ID || first.Conversation.Owner != *actor {
		t.Fatalf("assignment binding %+v", first)
	}
	if _, err = uuid.Parse(first.RunID); err != nil {
		t.Fatalf("run ID %q: %v", first.RunID, err)
	}
	commands, err := s.ConversationCommands(ctx, "tasks", first.Conversation.ID, 0, 10)
	if err != nil || len(commands) != 1 || commands[0].State != "queued" || commands[0].Command.Kind != "prompt" {
		t.Fatalf("initial queued prompt %+v: %v", commands, err)
	}
	promptID := commands[0].ID
	text := commands[0].Command.Text
	for _, part := range []string{task.ID, task.Title, ToolsFirstGuidance, "evaluate this task", "perform", EscalationGuidance} {
		if !strings.Contains(text, part) {
			t.Fatalf("initial prompt %q omitted %q", text, part)
		}
	}
	if task.Description != nil && *task.Description != "" && !strings.Contains(text, *task.Description) {
		t.Fatalf("initial prompt omitted description: %q", text)
	}
	if task.Details != nil && *task.Details != "" && !strings.Contains(text, *task.Details) {
		t.Fatalf("initial prompt omitted details: %q", text)
	}
	second, err := s.AdoptWorkerAssignment(ctx, "tasks", actor)
	if err != nil || second == nil || second.RunID != first.RunID || second.Conversation.ID != first.Conversation.ID {
		t.Fatalf("idempotent adoption %+v: %v", second, err)
	}
	commands, err = s.ConversationCommands(ctx, "tasks", second.Conversation.ID, 0, 10)
	if err != nil || len(commands) != 1 || commands[0].ID != promptID {
		t.Fatalf("repeated adoption changed prompt set %+v: %v", commands, err)
	}
}

func TestAdoptWorkerAssignmentWithGoalValidatesScopeBeforeRetryOrCreation(t *testing.T) {
	ctx := context.Background()
	s := taskStore(t)
	migrateTestAssignmentAdoption(t, s)
	actor := taskActor()
	taskGoal := "ship"
	task, err := s.InsertTask(ctx, TaskInsert{Project: "tasks", Title: "Scoped", Reporter: "fixture", Goal: &taskGoal}, actor)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.TransitionTask(ctx, "tasks", task.ID, "in_progress", actor); err != nil {
		t.Fatal(err)
	}
	if _, err = s.AdoptWorkerAssignmentWithGoal(ctx, "tasks", actor, nil); !errors.Is(err, ErrTaskConflict) {
		t.Fatalf("missing selected goal accepted: %v", err)
	}
	wrong := "Ship"
	if _, err = s.AdoptWorkerAssignmentWithGoal(ctx, "tasks", actor, &wrong); !errors.Is(err, ErrTaskConflict) {
		t.Fatalf("case-mismatched selected goal accepted: %v", err)
	}
	var count int
	if err = s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM amux_thread_runs").Scan(&count); err != nil || count != 0 {
		t.Fatalf("mismatched selection created binding count=%d err=%v", count, err)
	}
	selected := "  ship  "
	first, err := s.AdoptWorkerAssignmentWithGoal(ctx, "tasks", actor, &selected)
	if err != nil || first == nil {
		t.Fatalf("matching normalized selection: assignment=%+v err=%v", first, err)
	}
	second, err := s.AdoptWorkerAssignmentWithGoal(ctx, "tasks", actor, &taskGoal)
	if err != nil || second == nil || first.RunID != second.RunID || first.Conversation.ID != second.Conversation.ID {
		t.Fatalf("matching retry changed binding: first=%+v second=%+v err=%v", first, second, err)
	}
	if _, err = s.AdoptWorkerAssignmentWithGoal(ctx, "tasks", actor, &wrong); !errors.Is(err, ErrTaskConflict) {
		t.Fatalf("retry with wrong goal accepted: %v", err)
	}
	if _, err = s.AdoptWorkerAssignment(ctx, "tasks", actor); !errors.Is(err, ErrTaskConflict) {
		t.Fatalf("legacy nil-scope wrapper adopted tagged task on retry: %v", err)
	}
	commands, err := s.ConversationCommands(ctx, "tasks", first.Conversation.ID, 0, 10)
	if err != nil || len(commands) != 1 || commands[0].Command.Kind != "prompt" {
		t.Fatalf("adoption retry prompt count=%d commands=%+v err=%v", len(commands), commands, err)
	}
}

func TestAdoptWorkerAssignmentRequiresExactOwnerAndRejectsAmbiguity(t *testing.T) {
	ctx := context.Background()
	s := taskStore(t)
	migrateTestAssignmentAdoption(t, s)
	actor := taskActor()
	ownedInProgressTask(t, s, actor)
	otherInstance := *actor
	otherInstance.InstanceID = uuid.NewString()
	got, err := s.AdoptWorkerAssignment(ctx, "tasks", &otherInstance)
	if err != nil || got != nil {
		t.Fatalf("different instance adopted task: %+v, %v", got, err)
	}
	ownedInProgressTask(t, s, actor)
	if _, err = s.AdoptWorkerAssignment(ctx, "tasks", actor); !errors.Is(err, ErrConversationConflict) {
		t.Fatalf("ambiguous owner adoption: %v", err)
	}
}

func TestAdoptWorkerAssignmentRollsBackOnPromptInsertFailure(t *testing.T) {
	ctx := context.Background()
	s := taskStore(t)
	migrateTestAssignmentAdoption(t, s)
	actor := taskActor()
	ownedInProgressTask(t, s, actor)
	if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER fail_adoption_prompt BEFORE INSERT ON amux_thread_commands WHEN NEW.kind='prompt' BEGIN SELECT RAISE(ABORT,'injected prompt failure'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AdoptWorkerAssignment(ctx, "tasks", actor); err == nil {
		t.Fatal("prompt insertion failure was ignored")
	}
	var count int
	for _, table := range []string{"amux_thread_runs", "amux_threads", "amux_thread_commands"} {
		query := "SELECT COUNT(*) FROM " + table
		if err := s.db.QueryRowContext(ctx, query).Scan(&count); err != nil || count != 0 {
			t.Fatalf("partial adoption in %s: count %d, error %v", table, count, err)
		}
	}
}

func TestAdoptWorkerAssignmentBoundsEncodedPrompt(t *testing.T) {
	ctx := context.Background()
	s := taskStore(t)
	migrateTestAssignmentAdoption(t, s)
	actor := taskActor()
	task := ownedInProgressTask(t, s, actor)
	// Escaping makes this serialized command exceed 1 MiB even though the source
	// prompt text itself is within validateConversationCommand's text limit.
	if _, err := s.db.ExecContext(ctx, "UPDATE tasks SET description=? WHERE id=?", strings.Repeat("\n", 600_000), task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AdoptWorkerAssignment(ctx, "tasks", actor); !errors.Is(err, ErrConversationInput) {
		t.Fatalf("oversized encoded prompt returned %v", err)
	}
	var conversations, assignments int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM amux_threads").Scan(&conversations); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM amux_thread_runs").Scan(&assignments); err != nil {
		t.Fatal(err)
	}
	if conversations != 0 || assignments != 0 {
		t.Fatalf("oversized prompt left partial state: conversations=%d assignments=%d", conversations, assignments)
	}
}

func TestAdoptWorkerAssignmentCreatesFreshBindingForNewClaim(t *testing.T) {
	tests := []struct {
		name   string
		reopen bool
		unrun  bool
	}{
		{name: "resumed work"},
		{name: "reopened review fix", reopen: true},
		{name: "requeued before delivery", unrun: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			s := taskStore(t)
			migrateTestAssignmentAdoption(t, s)
			actor := taskActor()
			if _, err := s.db.ExecContext(ctx, "UPDATE projects SET kind='adhoc'"); err != nil {
				t.Fatal(err)
			}
			if _, err := s.RegisterTarget(ctx, "tasks", TargetRegistration{Origin: *actor, Generation: actor.InstanceID}, time.Now()); err != nil {
				t.Fatal(err)
			}
			task := ownedInProgressTask(t, s, actor)
			first, err := s.AdoptWorkerAssignment(ctx, "tasks", actor)
			if err != nil || first == nil {
				t.Fatalf("first claim adoption %+v: %v", first, err)
			}
			if !tt.unrun {
				opening, err := s.ConversationCommands(ctx, "tasks", first.Conversation.ID, 0, 10)
				if err != nil || len(opening) != 1 {
					t.Fatalf("opening prompt %+v: %v", opening, err)
				}
				if _, err := s.ClaimConversationCommand(ctx, "tasks", first.Conversation.ID, opening[0].ID, actor); err != nil {
					t.Fatal(err)
				}
				if _, err := s.FinishConversationCommand(ctx, "tasks", first.Conversation.ID, opening[0].ID, "done", actor); err != nil {
					t.Fatal(err)
				}
			}
			if tt.reopen {
				if _, err := s.CompleteTaskWork(ctx, "tasks", task.ID, strings.Repeat("a", 40), actor); err != nil {
					t.Fatal(err)
				}
				reviewer := machineSession(7)
				if _, err := s.ReopenTaskWithComment(ctx, "tasks", task.ID, reviewer.SessionID, "agent", "Fix the failing tests.", nil, &reviewer); err != nil {
					t.Fatal(err)
				}
			} else {
				if _, err = s.TransitionTask(ctx, "tasks", task.ID, "todo", actor); err != nil {
					t.Fatal(err)
				}
			}
			if _, err = s.TransitionTask(ctx, "tasks", task.ID, "in_progress", actor); err != nil {
				t.Fatal(err)
			}
			second, err := s.AdoptWorkerAssignment(ctx, "tasks", actor)
			if err != nil || second == nil || second.RunID == first.RunID || second.Conversation.ID != first.Conversation.ID {
				t.Fatalf("new claim reused prior adoption %+v: %v", second, err)
			}
			retry, err := s.AdoptWorkerAssignment(ctx, "tasks", actor)
			if err != nil || retry == nil || retry.RunID != second.RunID || retry.Conversation.ID != second.Conversation.ID {
				t.Fatalf("same claim retry changed binding %+v: %v", retry, err)
			}
			commands, err := s.ConversationCommands(ctx, "tasks", first.Conversation.ID, 0, 10)
			if err != nil || len(commands) != 2 || commands[0].Command.Kind != "prompt" || commands[1].Command.Kind != "prompt" {
				t.Fatalf("canonical conversation prompt count %d: %v", len(commands), err)
			}
			initial, followUp := commands[0].Command.Text, commands[1].Command.Text
			if tt.unrun {
				// Nobody ran the first opening prompt, so the new claim opens in full
				// and the superseded one cannot start the agent again once the task is done.
				if commands[0].State != "rejected" || commands[1].State != "queued" || followUp != initial {
					t.Errorf("superseded opening\n Recv: states=%q,%q same=%t\n Want rejected, queued and a full second opening", commands[0].State, commands[1].State, followUp == initial)
				}
				if _, err := s.CompleteTaskWork(ctx, "tasks", task.ID, strings.Repeat("a", 40), actor); err != nil {
					t.Fatal(err)
				}
				var queued int
				if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM amux_thread_commands WHERE conversation_id=? AND state='queued'", first.Conversation.ID).Scan(&queued); err != nil || queued != 0 {
					t.Errorf("prompts left for the finished task\n Recv: %#v (%v)\n Want 0", queued, err)
				}
				return
			}
			for _, want := range []string{task.ID, task.Title, "task_get", "latest comments", "reopened or resumed", "existing conversation history"} {
				if !strings.Contains(followUp, want) {
					t.Errorf("continuation\n Recv: %q\n Want substring %q", followUp, want)
				}
			}
			if !strings.Contains(initial, ToolsFirstGuidance) || strings.Contains(followUp, ToolsFirstGuidance) || strings.Contains(followUp, CompletionGuidance) || len(followUp) >= len(initial) {
				t.Errorf("prompt selection\n Recv: initial=%q continuation=%q\n Want full opening and short continuation", initial, followUp)
			}
		})
	}
}

func TestAssignmentPromptIncludesToolsFirstGuidanceNearTop(t *testing.T) {
	targetProject := "other-project"
	targetTaskID := "target-task-1"
	tests := []struct {
		name         string
		task         *Task
		wantContains []string
		wantAfter    string
	}{
		{
			name: "standard task prompt",
			task: &Task{ID: "task-1", Title: "Fix parser"},
			wantContains: []string{
				AssignmentMCPIntro,
				ToolsFirstGuidance,
				EscalationGuidance,
				CompletionGuidance,
				"Task ID: task-1",
			},
			wantAfter: "Please evaluate this task and perform it.",
		},
		{
			name: "task review prompt",
			task: &Task{ID: "task-2", Title: "Review parser", Labels: []string{"task-review"}},
			wantContains: []string{
				AssignmentMCPIntro,
				ToolsFirstGuidance,
				EscalationGuidance,
				"Task ID: task-2",
			},
			wantAfter: "Please evaluate this task and perform it.",
		},
		{
			name: "delegated completion inspection prompt",
			task: &Task{
				ID:                      "task-3",
				Title:                   "Inspect delegated work",
				Kind:                    "delegated",
				DelegationReady:         true,
				DelegatedToProjectIdent: &targetProject,
				DelegatedToTaskID:       &targetTaskID,
			},
			wantContains: []string{
				AssignmentMCPIntro,
				ToolsFirstGuidance,
				"[Amux delegated completion inspection]",
				"Target task ID: target-task-1",
			},
			wantAfter: "[Amux delegated completion inspection]",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := AssignmentPrompt(tt.task)
			for _, want := range tt.wantContains {
				if !strings.Contains(got, want) {
					t.Errorf("AssignmentPrompt(%s) missing %q in %q", tt.task.ID, want, got)
				}
			}
			introIdx := strings.Index(got, AssignmentMCPIntro)
			toolsIdx := strings.Index(got, ToolsFirstGuidance)
			afterIdx := strings.Index(got, tt.wantAfter)
			if introIdx < 0 || toolsIdx <= introIdx || afterIdx <= toolsIdx {
				t.Errorf("AssignmentPrompt(%s) ordering mismatch: intro=%d tools=%d body=%d in %q", tt.task.ID, introIdx, toolsIdx, afterIdx, got)
			}
		})
	}
}
