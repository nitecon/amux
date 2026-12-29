package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nitecon/amux/worker/identity/agent"
)

func TestDelegationReadinessGatesEveryNativeClaimAndPromptsForInspection(t *testing.T) {
	ctx := context.Background()
	s := taskStore(t)
	if err := s.InsertProject(ctx, fixtureProject("delegated-target")); err != nil {
		t.Fatal(err)
	}
	actor := taskActor()
	goal := "source goal"
	parent, err := s.InsertTask(ctx, TaskInsert{Project: "tasks", Title: "Parent", Reporter: "fixture", Goal: &goal}, actor)
	if err != nil {
		t.Fatal(err)
	}
	input := TaskDelegationInput{SourceProject: "tasks", TargetProject: "delegated-target", Title: "Implement", Reporter: "fixture", ParentID: &parent.ID}
	result, err := s.DelegateTask(ctx, input, actor)
	if err != nil {
		t.Fatal(err)
	}
	if result.SourceTask.DelegationReady {
		t.Fatal("unfinished target reported ready")
	}
	if _, err := s.TransitionTask(ctx, input.SourceProject, result.SourceTask.ID, "in_progress", actor); !errors.Is(err, ErrTaskConflict) {
		t.Fatalf("source tracker claimed before target completion: %v", err)
	}
	eligible, err := assignmentEligible(ctx, s.db, result.SourceTask, assignmentCandidate{origin: *actor})
	if err != nil || eligible {
		t.Fatalf("unfinished delegated tracker eligible=%t err=%v", eligible, err)
	}

	if _, err := s.UpdateTaskWorkflow(ctx, input.TargetProject, result.TargetTask.ID, TaskWorkflowUpdate{
		Status: "done", Changeset: json.RawMessage("null"), Policy: TaskTransitionPolicy{HumanRequest: true},
	}, nil); err != nil {
		t.Fatal(err)
	}
	source, err := s.Task(ctx, input.SourceProject, result.SourceTask.ID)
	if err != nil || source == nil || !source.Task.DelegationReady || source.Task.OwnerOrigin != nil {
		t.Fatalf("target completion did not release and ready source tracker: %+v %v", source, err)
	}
	events, err := s.TaskEvents(ctx, EventQuery{TaskID: &source.Task.ID})
	if err != nil {
		t.Fatal(err)
	}
	visibleReadyResult := false
	for _, event := range events {
		var snapshot Task
		if err := json.Unmarshal(event.Task, &snapshot); err != nil {
			t.Fatal(err)
		}
		visibleReadyResult = visibleReadyResult || snapshot.Kind == "delegated" && snapshot.DelegationReady
	}
	if !visibleReadyResult {
		t.Fatal("task stream did not retain delegated target completion readiness")
	}
	listed, err := s.Tasks(ctx, input.SourceProject, []string{"todo"}, true)
	listedReady := false
	for _, candidate := range listed {
		if candidate.ID == result.SourceTask.ID {
			listedReady = candidate.DelegationReady
		}
	}
	if err != nil || !listedReady {
		t.Fatalf("task list missed delegation readiness: %+v %v", listed, err)
	}
	eligible, err = assignmentEligible(ctx, s.db, source.Task, assignmentCandidate{origin: *actor})
	if err != nil || !eligible {
		t.Fatalf("completed target did not make source tracker assignable: eligible=%t err=%v", eligible, err)
	}
	prompt := AssignmentPrompt(&source.Task)
	if !strings.Contains(prompt, "Inspect that target task") || !strings.Contains(prompt, result.TargetTask.ID) || strings.Contains(prompt, "perform it") || strings.Contains(prompt, "Do not redo the delegated implementation") == false {
		t.Fatalf("delegated adoption prompt would redo work or omit inspection: %s", prompt)
	}
	claimed, err := s.TransitionTask(ctx, input.SourceProject, result.SourceTask.ID, "in_progress", actor)
	if err != nil || claimed.Status != "in_progress" {
		t.Fatalf("ready source tracker claim failed: %+v %v", claimed, err)
	}
	target, err := s.Task(ctx, input.TargetProject, result.TargetTask.ID)
	if err != nil || target == nil || !containsSystemComment(target.Comments, "selected an agent to inspect") {
		t.Fatalf("claim path omitted target inspection comment: %+v %v", target, err)
	}
}

func TestUnreadyDelegatedTrackerStillDeliversExplicitRequesterResults(t *testing.T) {
	actor := taskActor()
	requester := RegisteredTargetIdentity{Origin: *actor, Generation: "99999999-9999-4999-8999-999999999999"}
	task, err := json.Marshal(map[string]any{
		"id": "source-task", "kind": "delegated", "delegation_ready": false,
		"status": "done", "labels": []string{}, "owner_origin": nil,
		"requester": requester, "routing": map[string]string{"mode": "auto"},
	})
	if err != nil {
		t.Fatal(err)
	}
	requesterAgent := notifierAgent{SessionID: actor.SessionID, InstanceID: actor.InstanceID, OS: actor.OS, Generation: &requester.Generation}
	if !routerNotifierRecipient("task_completed", task, json.RawMessage("null"), requesterAgent) {
		t.Fatal("source tracker readiness suppressed the explicit requester result")
	}
	if routerNotifierNewTask("task.created", task) {
		t.Fatal("unready source tracker was announced as newly actionable work")
	}
}

func TestDelegateTaskRejectsNilRequesterGeneration(t *testing.T) {
	ctx := context.Background()
	s := taskStore(t)
	if err := s.InsertProject(ctx, fixtureProject("delegated-target")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, "UPDATE projects SET kind='adhoc' WHERE ident='tasks'"); err != nil {
		t.Fatal(err)
	}
	actor := taskActor()
	registered, err := s.RegisterTarget(ctx, "tasks", TargetRegistration{
		Origin: *actor, Generation: "99999999-9999-4999-8999-999999999999",
	}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	parent, err := s.InsertTask(ctx, TaskInsert{Project: "tasks", Title: "Parent", Reporter: "fixture"}, actor)
	if err != nil {
		t.Fatal(err)
	}
	registered.Target.Generation = "00000000-0000-0000-0000-000000000000"
	input := TaskDelegationInput{
		SourceProject: "tasks", TargetProject: "delegated-target", Title: "Implement", Reporter: "fixture",
		ParentID: &parent.ID, Requester: &registered.Target,
	}
	if _, err := s.DelegateTask(ctx, input, actor); !errors.Is(err, ErrTaskDelegation) {
		t.Fatalf("nil requester generation error=%v, want ErrTaskDelegation", err)
	}
}

func TestDelegateTaskCreatesAtomicCrossProjectHierarchyAndUnassignedTarget(t *testing.T) {
	s, ctx, parent, actor := delegationContractFixture(t)
	assertDelegationProjectForeignKeys(t, s.db)
	input := delegationContractInput(parent.ID)
	result, err := s.DelegateTask(ctx, input, actor)
	if err != nil {
		t.Fatal(err)
	}

	source, target := &result.SourceTask, &result.TargetTask
	if source.ProjectIdent != input.SourceProject || source.Kind != "delegated" || source.DelegatedToProjectIdent == nil || *source.DelegatedToProjectIdent != input.TargetProject || source.DelegatedToTaskID == nil || *source.DelegatedToTaskID != target.ID {
		t.Fatalf("wrong source tracking task: %+v", source)
	}
	if source.Parent == nil || source.Parent.ID != parent.ID || source.Parent.ProjectIdent != input.SourceProject {
		t.Fatalf("source task is not attached to its source-project parent: %+v", source.Parent)
	}
	if source.OwnerOrigin == nil || *source.OwnerOrigin != *actor || source.OwnerAgentID == nil || *source.OwnerAgentID != actor.SessionID {
		t.Fatalf("native source ownership was not retained: %+v", source)
	}
	if source.Goal != nil {
		t.Fatalf("delegation copied parent goal onto source tracker: %q", *source.Goal)
	}
	if target.ProjectIdent != input.TargetProject || target.Status != "todo" || target.OwnerOrigin != nil || target.OwnerAgentID != nil || target.StartedAt != nil {
		t.Fatalf("delegated target was not queued unowned: %+v", target)
	}
	if target.Parent == nil || target.Parent.ID != source.ID || target.Parent.ProjectIdent != input.SourceProject {
		t.Fatalf("target is not attached to the cross-project source tracker: %+v", target.Parent)
	}
	if target.Goal != nil {
		t.Fatalf("delegation copied source goal onto target: %q", *target.Goal)
	}
	if result.MessageID <= 0 {
		t.Fatalf("delegation omitted durable target-project notice ID: %d", result.MessageID)
	}

	for _, task := range []*Task{source, target} {
		events, err := s.TaskEvents(ctx, EventQuery{TaskID: &task.ID})
		if err != nil {
			t.Fatal(err)
		}
		var created *TaskEvent
		for i := range events {
			if events[i].Kind == "task_created" {
				created = &events[i]
				break
			}
		}
		if created == nil {
			t.Fatalf("no creation event for delegated task %s", task.ID)
		}
		var snapshot Task
		if err := json.Unmarshal(created.Task, &snapshot); err != nil || snapshot.Parent == nil || snapshot.Parent.ID != task.Parent.ID || snapshot.Parent.ProjectIdent != task.Parent.ProjectIdent {
			t.Fatalf("creation event missed parent snapshot for %s: %+v %v", task.ID, snapshot.Parent, err)
		}
		assertDelegationReadySnapshot(t, created.Task, false)
		if task.ID == source.ID {
			if snapshot.Kind != "delegated" || snapshot.DelegatedToProjectIdent == nil || *snapshot.DelegatedToProjectIdent != input.TargetProject || snapshot.DelegatedToTaskID == nil || *snapshot.DelegatedToTaskID != target.ID {
				t.Fatalf("source creation event missed delegated link snapshot: %+v", snapshot)
			}
		} else if snapshot.OwnerOrigin != nil || snapshot.OwnerAgentID != nil || snapshot.Status != "todo" {
			t.Fatalf("target creation event must remain queued and unowned: %+v", snapshot)
		}
	}
	for _, task := range []*Task{source, target} {
		var outboxTaskJSON string
		err := s.db.QueryRowContext(ctx, `SELECT task_json
			FROM router_task_outbox WHERE kind='created' AND json_extract(task_json,'$.id')=? ORDER BY id DESC LIMIT 1`, task.ID).Scan(&outboxTaskJSON)
		if err != nil {
			t.Fatalf("read created router outbox snapshot for %s: %v", task.ID, err)
		}
		var outboxTask Task
		if err := json.Unmarshal([]byte(outboxTaskJSON), &outboxTask); err != nil || outboxTask.Parent == nil || outboxTask.Parent.ID != task.Parent.ID || outboxTask.Parent.ProjectIdent != task.Parent.ProjectIdent {
			t.Fatalf("created router outbox snapshot missed hierarchy for %s: %+v %v", task.ID, outboxTask.Parent, err)
		}
		assertDelegationReadySnapshot(t, json.RawMessage(outboxTaskJSON), false)
		if task.ID == source.ID {
			if outboxTask.Kind != "delegated" || outboxTask.DelegatedToProjectIdent == nil || *outboxTask.DelegatedToProjectIdent != input.TargetProject || outboxTask.DelegatedToTaskID == nil || *outboxTask.DelegatedToTaskID != target.ID {
				t.Fatalf("source router outbox missed delegated link snapshot: %+v", outboxTask)
			}
		} else if outboxTask.OwnerOrigin != nil || outboxTask.OwnerAgentID != nil || outboxTask.Status != "todo" {
			t.Fatalf("target router outbox must remain queued and unowned: %+v", outboxTask)
		}
	}
	var delegationRows int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM task_delegations WHERE source_project_ident=? AND source_task_id=?
		AND target_project_ident=? AND target_task_id=?`, source.ProjectIdent, source.ID, target.ProjectIdent, target.ID).Scan(&delegationRows); err != nil || delegationRows != 1 {
		t.Fatalf("delegation link count=%d err=%v", delegationRows, err)
	}
}

func assertDelegationReadySnapshot(t *testing.T, raw json.RawMessage, want bool) {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	value, ok := fields["delegation_ready"]
	if !ok {
		t.Fatal("delegation task snapshot omitted delegation_ready")
	}
	var ready bool
	if err := json.Unmarshal(value, &ready); err != nil || ready != want {
		t.Fatalf("delegation_ready=%s err=%v, want %t", value, err, want)
	}
}

func TestDelegateTaskRequiresValidSourceParentWithoutEffects(t *testing.T) {
	s, ctx, _, actor := delegationContractFixture(t)
	otherParent, err := s.InsertTask(ctx, TaskInsert{Project: "target", Title: "Wrong-project parent", Reporter: "fixture"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	before := delegationContractCounts(t, s, ctx)
	for name, parentID := range map[string]*string{
		"missing":             nil,
		"unknown":             stringPointer("missing-parent"),
		"wrong project scope": &otherParent.ID,
	} {
		t.Run(name, func(t *testing.T) {
			input := delegationContractInputPtr(parentID)
			if _, err := s.DelegateTask(ctx, input, actor); err == nil {
				t.Fatal("invalid/missing source parent was accepted for a native delegation")
			}
			if after := delegationContractCounts(t, s, ctx); after != before {
				t.Fatalf("invalid parent created partial delegation effects: before=%+v after=%+v", before, after)
			}
		})
	}
}

func TestDelegateTaskRegisteredRequesterRequiresCurrentSameOriginAndCompatibleOS(t *testing.T) {
	t.Run("current same-origin registration is returned exactly", func(t *testing.T) {
		s, ctx, parent, actor := delegationContractFixture(t)
		if _, err := s.db.ExecContext(ctx, "UPDATE projects SET kind='adhoc' WHERE ident='tasks'"); err != nil {
			t.Fatal(err)
		}
		generation := "99999999-9999-4999-8999-999999999999"
		registered, err := s.RegisterTarget(ctx, "tasks", TargetRegistration{Origin: *actor, Generation: generation}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		input := delegationContractInput(parent.ID)
		input.Requester = &registered.Target
		result, err := s.DelegateTask(ctx, input, actor)
		if err != nil {
			t.Fatal(err)
		}
		var requester RegisteredTargetIdentity
		if err := json.Unmarshal(result.SourceTask.Requester, &requester); err != nil || requester != registered.Target {
			t.Fatalf("source task requester receipt=%+v want=%+v err=%v", requester, registered.Target, err)
		}
		events, err := s.TaskEvents(ctx, EventQuery{TaskID: &result.SourceTask.ID})
		if err != nil {
			t.Fatal(err)
		}
		var createdTask *Task
		for i := range events {
			if events[i].Kind == "task_created" {
				createdTask = new(Task)
				if err := json.Unmarshal(events[i].Task, createdTask); err != nil {
					t.Fatal(err)
				}
				break
			}
		}
		var eventRequester RegisteredTargetIdentity
		if createdTask == nil || json.Unmarshal(createdTask.Requester, &eventRequester) != nil || eventRequester != registered.Target {
			t.Fatalf("source creation event dropped requester subscription: %+v", createdTask)
		}
		var outboxJSON string
		if err := s.db.QueryRowContext(ctx, `SELECT task_json FROM router_task_outbox WHERE kind='created' AND json_extract(task_json,'$.id')=? ORDER BY id DESC LIMIT 1`, result.SourceTask.ID).Scan(&outboxJSON); err != nil {
			t.Fatal(err)
		}
		var outboxTask Task
		var outboxRequester RegisteredTargetIdentity
		if err := json.Unmarshal([]byte(outboxJSON), &outboxTask); err != nil || json.Unmarshal(outboxTask.Requester, &outboxRequester) != nil || outboxRequester != registered.Target {
			t.Fatalf("source router outbox dropped requester subscription: %+v %v", outboxTask.Requester, err)
		}
		if len(result.TargetTask.Requester) != 0 {
			t.Fatalf("requester authority leaked to destination task: %s", result.TargetTask.Requester)
		}
	})

	for _, test := range []struct {
		name      string
		requester func(*agent.Origin, string) RegisteredTargetIdentity
		seenAt    func() time.Time
		labels    []string
	}{
		{
			name: "foreign registered origin",
			requester: func(_ *agent.Origin, generation string) RegisteredTargetIdentity {
				foreign := *taskActor()
				foreign.SessionID = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
				foreign.InstanceID = "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
				return RegisteredTargetIdentity{Origin: foreign, Generation: generation}
			},
			seenAt: time.Now,
		},
		{
			name: "stale generation",
			requester: func(actor *agent.Origin, _ string) RegisteredTargetIdentity {
				return RegisteredTargetIdentity{Origin: *actor, Generation: "88888888-8888-4888-8888-888888888888"}
			},
			seenAt: time.Now,
		},
		{
			name: "expired registration",
			requester: func(actor *agent.Origin, generation string) RegisteredTargetIdentity {
				return RegisteredTargetIdentity{Origin: *actor, Generation: generation}
			},
			seenAt: func() time.Time {
				return time.Now().Add(-time.Duration(targetRegistrationLease)*time.Millisecond - time.Second)
			},
		},
		{
			name: "OS mismatch",
			requester: func(actor *agent.Origin, generation string) RegisteredTargetIdentity {
				return RegisteredTargetIdentity{Origin: *actor, Generation: generation}
			},
			seenAt: time.Now,
			labels: []string{"os:windows"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			s, ctx, parent, actor := delegationContractFixture(t)
			if _, err := s.db.ExecContext(ctx, "UPDATE projects SET kind='adhoc' WHERE ident='tasks'"); err != nil {
				t.Fatal(err)
			}
			generation := "99999999-9999-4999-8999-999999999999"
			registrationOrigin := *actor
			if test.name == "foreign registered origin" {
				registrationOrigin = *taskActor()
				registrationOrigin.SessionID = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
				registrationOrigin.InstanceID = "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
			}
			if _, err := s.RegisterTarget(ctx, "tasks", TargetRegistration{Origin: registrationOrigin, Generation: generation}, test.seenAt()); err != nil {
				t.Fatal(err)
			}
			requester := test.requester(actor, generation)
			input := delegationContractInput(parent.ID)
			input.Requester, input.Labels = &requester, test.labels
			before := delegationContractCounts(t, s, ctx)
			if _, err := s.DelegateTask(ctx, input, actor); err == nil {
				t.Fatal("invalid requester was accepted")
			}
			if after := delegationContractCounts(t, s, ctx); after != before {
				t.Fatalf("invalid requester created delegation effects: before=%+v after=%+v", before, after)
			}
		})
	}
}

func TestDelegateTaskRejectsRequesterAfterSourceBindingChanges(t *testing.T) {
	for _, change := range []string{"canonical remote rebound", "source project archived"} {
		t.Run(change, func(t *testing.T) {
			s, ctx, parent, actor := delegationContractFixture(t)
			const originalRemote = "github.com/example/source-original"
			if _, err := s.db.ExecContext(ctx, "UPDATE projects SET kind='repo',canonical_remote=? WHERE ident='tasks'", originalRemote); err != nil {
				t.Fatal(err)
			}
			generation := "99999999-9999-4999-8999-999999999999"
			registered, err := s.RegisterTarget(ctx, "tasks", TargetRegistration{
				Origin: *actor, Generation: generation, CanonicalRemote: stringPointer(originalRemote),
			}, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			input := delegationContractInput(parent.ID)
			input.Requester = &registered.Target

			if change == "canonical remote rebound" {
				if _, err := s.db.ExecContext(ctx, "UPDATE projects SET canonical_remote='github.com/example/source-replacement' WHERE ident='tasks'"); err != nil {
					t.Fatal(err)
				}
			} else if _, err := s.SetProjectArchived(ctx, "tasks", true); err != nil {
				t.Fatal(err)
			}

			before := delegationContractCounts(t, s, ctx)
			if _, err := s.DelegateTask(ctx, input, actor); err == nil {
				t.Fatal("requester registration remained authoritative after source binding changed")
			}
			if after := delegationContractCounts(t, s, ctx); after != before {
				t.Fatalf("stale requester binding created delegation effects: before=%+v after=%+v", before, after)
			}
		})
	}
}

func TestDelegateTaskLateNoticeFailureRollsBackEntireTaskTree(t *testing.T) {
	s, ctx, parent, actor := delegationContractFixture(t)
	before := delegationContractCounts(t, s, ctx)
	if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER fail_delegation_notice BEFORE INSERT ON messages
		WHEN NEW.subject='Delegated task created' BEGIN SELECT RAISE(ABORT,'injected late delegation failure'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DelegateTask(ctx, delegationContractInput(parent.ID), actor); err == nil {
		t.Fatal("injected late notice failure did not abort delegation")
	}
	if after := delegationContractCounts(t, s, ctx); after != before {
		t.Fatalf("late failure left partial delegation state: before=%+v after=%+v", before, after)
	}
}

func TestDelegatedTargetCompletionWaitsForSourceAcceptance(t *testing.T) {
	s, ctx, parent, actor := delegationContractFixture(t)
	result, err := s.DelegateTask(ctx, delegationContractInput(parent.ID), actor)
	if err != nil {
		t.Fatal(err)
	}
	targetDone, err := s.UpdateTaskWorkflow(ctx, result.TargetTask.ProjectIdent, result.TargetTask.ID, TaskWorkflowUpdate{
		Status: "done", Changeset: json.RawMessage("null"), Policy: TaskTransitionPolicy{HumanRequest: true},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if targetDone.Status != "done" {
		t.Fatalf("target did not complete: %+v", targetDone)
	}
	source, err := s.Task(ctx, result.SourceTask.ProjectIdent, result.SourceTask.ID)
	if err != nil || source.Task.Status != "todo" {
		t.Fatalf("target completion auto-accepted or closed the source tracker: %+v %v", source, err)
	}
	var completedAt sql.NullInt64
	if err := s.db.QueryRowContext(ctx, "SELECT completed_at FROM task_delegations WHERE source_task_id=?", result.SourceTask.ID).Scan(&completedAt); err != nil {
		t.Fatal(err)
	}
	if completedAt.Valid {
		t.Fatal("target completion recorded source acceptance")
	}

	sourceDone, err := s.UpdateTaskWorkflow(ctx, result.SourceTask.ProjectIdent, result.SourceTask.ID, TaskWorkflowUpdate{
		Status: "done", Changeset: json.RawMessage("null"), Policy: TaskTransitionPolicy{HumanRequest: true},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if sourceDone.Status != "done" {
		t.Fatalf("source acceptance did not close tracker: %+v", sourceDone)
	}
	if err := s.db.QueryRowContext(ctx, "SELECT completed_at FROM task_delegations WHERE source_task_id=?", result.SourceTask.ID).Scan(&completedAt); err != nil || !completedAt.Valid {
		t.Fatalf("source acceptance did not complete delegation: %v %v", completedAt, err)
	}
	target, err := s.Task(ctx, result.TargetTask.ProjectIdent, result.TargetTask.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !containsSystemComment(target.Comments, "confirmed") {
		t.Fatalf("accepted delegation did not leave confirmation on target: %+v", target.Comments)
	}
}

func TestDelegatedSourceEarlyCloseDoesNotAcceptUnfinishedTarget(t *testing.T) {
	s, ctx, parent, actor := delegationContractFixture(t)
	result, err := s.DelegateTask(ctx, delegationContractInput(parent.ID), actor)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateTaskWorkflow(ctx, result.SourceTask.ProjectIdent, result.SourceTask.ID, TaskWorkflowUpdate{
		Status: "done", Changeset: json.RawMessage("null"), Policy: TaskTransitionPolicy{HumanRequest: true},
	}, nil); err != nil {
		t.Fatal(err)
	}
	var completedAt sql.NullInt64
	if err := s.db.QueryRowContext(ctx, "SELECT completed_at FROM task_delegations WHERE source_task_id=?", result.SourceTask.ID).Scan(&completedAt); err != nil {
		t.Fatal(err)
	}
	if completedAt.Valid {
		t.Fatal("closing source before target completion accepted the delegation")
	}
	if _, err := s.UpdateTaskWorkflow(ctx, result.TargetTask.ProjectIdent, result.TargetTask.ID, TaskWorkflowUpdate{
		Status: "done", Changeset: json.RawMessage("null"), Policy: TaskTransitionPolicy{HumanRequest: true},
	}, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRowContext(ctx, "SELECT completed_at FROM task_delegations WHERE source_task_id=?", result.SourceTask.ID).Scan(&completedAt); err != nil {
		t.Fatal(err)
	}
	if completedAt.Valid {
		t.Fatal("later target completion silently accepted an already-closed source tracker")
	}
}

func TestDelegationMigrationPreservesImportedRustHistoryAndNullsPurgedMessage(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "delegation-profile.db")
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	for _, project := range []string{"tasks", "target"} {
		if err := s.InsertProject(ctx, fixtureProject(project)); err != nil {
			t.Fatal(err)
		}
	}
	parent, err := s.InsertTask(ctx, TaskInsert{Project: "tasks", Title: "Parent", Reporter: "fixture"}, taskActor())
	if err != nil {
		t.Fatal(err)
	}
	result, err := s.DelegateTask(ctx, delegationContractInput(parent.ID), taskActor())
	if err != nil {
		s.Close()
		t.Fatal(err)
	}
	if result.MessageID <= 0 {
		s.Close()
		t.Fatal("fixture delegation has no referenced message")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	legacy, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	legacy.SetMaxOpenConns(1)
	var delegationID, sourceProject, sourceID, targetProject, targetID string
	var requesterID, requesterHost sql.NullString
	var createdAt int64
	if err := legacy.QueryRowContext(ctx, `SELECT id,source_project_ident,source_task_id,target_project_ident,target_task_id,
		requester_agent_id,requester_hostname,created_at FROM task_delegations WHERE source_task_id=?`, result.SourceTask.ID).
		Scan(&delegationID, &sourceProject, &sourceID, &targetProject, &targetID, &requesterID, &requesterHost, &createdAt); err != nil {
		legacy.Close()
		t.Fatal(err)
	}
	if _, err := legacy.ExecContext(ctx, `PRAGMA foreign_keys=OFF;
		DROP TABLE task_delegations;
		CREATE TABLE task_delegations (
			id TEXT PRIMARY KEY,
			source_project_ident TEXT NOT NULL REFERENCES projects(ident),
			source_task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
			target_project_ident TEXT NOT NULL REFERENCES projects(ident),
			target_task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
			requester_agent_id TEXT,
			requester_hostname TEXT,
			created_at INTEGER NOT NULL,
			completed_at INTEGER,
			completion_message_id INTEGER REFERENCES messages(id) ON DELETE CASCADE
		);
		CREATE UNIQUE INDEX idx_task_delegations_source ON task_delegations(source_project_ident,source_task_id);
		CREATE UNIQUE INDEX idx_task_delegations_target ON task_delegations(target_project_ident,target_task_id);`); err != nil {
		legacy.Close()
		t.Fatal(err)
	}
	if _, err := legacy.ExecContext(ctx, `INSERT INTO task_delegations(id,source_project_ident,source_task_id,target_project_ident,target_task_id,
		requester_agent_id,requester_hostname,created_at,completed_at,completion_message_id) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		delegationID, sourceProject, sourceID, targetProject, targetID, nullableDBValue(requesterID), nullableDBValue(requesterHost), createdAt, 123, result.MessageID); err != nil {
		legacy.Close()
		t.Fatal(err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	var deleteRule string
	if err := reopened.db.QueryRowContext(ctx, `SELECT on_delete FROM pragma_foreign_key_list('task_delegations') WHERE "from"='completion_message_id'`).Scan(&deleteRule); err != nil || strings.ToUpper(deleteRule) != "SET NULL" {
		t.Fatalf("legacy completion FK action=%q err=%v", deleteRule, err)
	}
	assertDelegationProjectForeignKeys(t, reopened.db)
	if _, err := reopened.db.ExecContext(ctx, "DELETE FROM messages WHERE id=?", result.MessageID); err != nil {
		t.Fatal(err)
	}
	var retainedCompletedAt int64
	var retainedMessage sql.NullInt64
	if err := reopened.db.QueryRowContext(ctx, "SELECT completed_at,completion_message_id FROM task_delegations WHERE id=?", delegationID).Scan(&retainedCompletedAt, &retainedMessage); err != nil || retainedCompletedAt != 123 || retainedMessage.Valid {
		t.Fatalf("message purge lost delegation history: completed_at=%d message=%+v err=%v", retainedCompletedAt, retainedMessage, err)
	}
}

type delegationCounts struct {
	Tasks, Parents, Links, Comments, Messages, Events, Outbox int64
}

func delegationContractCounts(t *testing.T, s *Store, ctx context.Context) delegationCounts {
	t.Helper()
	var counts delegationCounts
	for _, query := range []struct {
		name string
		into *int64
		sql  string
	}{
		{"tasks", &counts.Tasks, "SELECT COUNT(*) FROM tasks"},
		{"parents", &counts.Parents, "SELECT COUNT(*) FROM task_subtasks"},
		{"delegations", &counts.Links, "SELECT COUNT(*) FROM task_delegations"},
		{"comments", &counts.Comments, "SELECT COUNT(*) FROM task_comments"},
		{"messages", &counts.Messages, "SELECT COUNT(*) FROM messages"},
		{"events", &counts.Events, "SELECT COUNT(*) FROM task_events"},
		{"outbox", &counts.Outbox, "SELECT COUNT(*) FROM router_task_outbox"},
	} {
		if err := s.db.QueryRowContext(ctx, query.sql).Scan(query.into); err != nil {
			t.Fatalf("count %s: %v", query.name, err)
		}
	}
	return counts
}

func nullableDBValue(value sql.NullString) any {
	if !value.Valid {
		return nil
	}
	return value.String
}

func assertDelegationProjectForeignKeys(t *testing.T, db *sql.DB) {
	t.Helper()
	rows, err := db.Query(`SELECT "from","table","to" FROM pragma_foreign_key_list('task_delegations')`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	projects := map[string]bool{}
	for rows.Next() {
		var from, table, to string
		if err := rows.Scan(&from, &table, &to); err != nil {
			t.Fatal(err)
		}
		if table == "projects" && to == "ident" {
			projects[from] = true
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !projects["source_project_ident"] || !projects["target_project_ident"] {
		t.Fatalf("delegation project foreign keys missing: %+v", projects)
	}
}

func delegationContractFixture(t *testing.T) (*Store, context.Context, *Task, *agent.Origin) {
	t.Helper()
	s := taskStore(t)
	ctx := context.Background()
	if err := s.InsertProject(ctx, fixtureProject("target")); err != nil {
		t.Fatal(err)
	}
	actor := taskActor()
	goal := "release"
	parent, err := s.InsertTask(ctx, TaskInsert{Project: "tasks", Title: "Parent", Reporter: "fixture", Goal: &goal}, actor)
	if err != nil {
		t.Fatal(err)
	}
	return s, ctx, parent, actor
}

func delegationContractInput(parentID string) TaskDelegationInput {
	return delegationContractInputPtr(&parentID)
}

func delegationContractInputPtr(parentID *string) TaskDelegationInput {
	description := "Delegation context"
	details := "Build the dependency and report its verification."
	return TaskDelegationInput{
		SourceProject: "tasks", TargetProject: "target", Title: "Build dependency", Reporter: "fixture",
		ParentID: parentID, Description: &description, Details: &details,
	}
}

func containsSystemComment(comments []TaskComment, fragment string) bool {
	for _, comment := range comments {
		if comment.AuthorType == "system" && strings.Contains(strings.ToLower(comment.Content), strings.ToLower(fragment)) {
			return true
		}
	}
	return false
}

func TestTaskDelegationUpdateUsesOnlySourceLookupAndAllowsOrdinaryOwnedMetadata(t *testing.T) {
	s, ctx, parent, actor := delegationContractFixture(t)
	delegated, err := s.DelegateTask(ctx, delegationContractInput(parent.ID), actor)
	if err != nil {
		t.Fatal(err)
	}
	before := delegationUpdateCounts(t, s)
	for _, lookup := range []struct{ project, id string }{
		{delegated.TargetTask.ProjectIdent, delegated.SourceTask.ID},
		{delegated.SourceTask.ProjectIdent, delegated.TargetTask.ID},
	} {
		if _, err := s.UpdateTaskDelegationContract(ctx, lookup.project, lookup.id, TaskDelegationUpdate{}, actor); !errors.Is(err, ErrTaskNotFound) {
			t.Fatalf("non-source lookup (%s,%s) err=%v, want task not found", lookup.project, lookup.id, err)
		}
	}
	if after := delegationUpdateCounts(t, s); after != before {
		t.Fatalf("source-only lookup failures left effects: before=%+v after=%+v", before, after)
	}

	title := "Owner-independent metadata edit (DELEGATED)"
	description := "Updated without changing the active claim."
	updated, err := s.UpdateTaskDelegationContract(ctx, delegated.SourceTask.ProjectIdent, delegated.SourceTask.ID, TaskDelegationUpdate{
		Title: &title, Description: &description,
	}, nil)
	if err != nil {
		t.Fatalf("ordinary metadata update was incorrectly blocked by task ownership: %v", err)
	}
	if updated.SourceTask.Title != title || updated.TargetTask.Title != "Owner-independent metadata edit" || updated.SourceTask.OwnerOrigin == nil || *updated.SourceTask.OwnerOrigin != *actor {
		t.Fatalf("metadata update changed title mirroring or ownership: source=%+v target=%+v", updated.SourceTask, updated.TargetTask)
	}

	labels := []string{"os:windows"}
	stableSource := updated.SourceTask
	stableTarget := updated.TargetTask
	stableCounts := delegationUpdateCounts(t, s)
	if _, err := s.UpdateTaskDelegationContract(ctx, delegated.SourceTask.ProjectIdent, delegated.SourceTask.ID, TaskDelegationUpdate{Labels: labels}, nil); !errors.Is(err, ErrTaskOwnership) {
		t.Fatalf("OS retag without the current owner was accepted: %v", err)
	}
	afterSource, err := s.Task(ctx, delegated.SourceTask.ProjectIdent, delegated.SourceTask.ID)
	if err != nil {
		t.Fatal(err)
	}
	afterTarget, err := s.Task(ctx, delegated.TargetTask.ProjectIdent, delegated.TargetTask.ID)
	if err != nil {
		t.Fatal(err)
	}
	// The queue reason is derived when a task is read; it is not task state.
	afterSource.Task.QueueReason, afterTarget.Task.QueueReason = "", ""
	if !reflect.DeepEqual(stableSource, afterSource.Task) || !reflect.DeepEqual(stableTarget, afterTarget.Task) || delegationUpdateCounts(t, s) != stableCounts {
		t.Fatal("rejected OS retag changed either task or emitted effects")
	}
}

func TestTaskDelegationUpdateSecondSideCommentAndNudgeFailuresRollbackEverything(t *testing.T) {
	for _, failure := range []string{"target task update", "target contract comment", "target project nudge"} {
		t.Run(failure, func(t *testing.T) {
			s, ctx, parent, actor := delegationContractFixture(t)
			delegated, err := s.DelegateTask(ctx, delegationContractInput(parent.ID), actor)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.TransitionTask(ctx, delegated.TargetTask.ProjectIdent, delegated.TargetTask.ID, "in_progress", actor); err != nil {
				t.Fatal(err)
			}
			beforeSource, err := s.Task(ctx, delegated.SourceTask.ProjectIdent, delegated.SourceTask.ID)
			if err != nil {
				t.Fatal(err)
			}
			beforeTarget, err := s.Task(ctx, delegated.TargetTask.ProjectIdent, delegated.TargetTask.ID)
			if err != nil {
				t.Fatal(err)
			}
			beforeCounts := delegationUpdateCounts(t, s)
			switch failure {
			case "target task update":
				if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER fail_delegation_contract_target BEFORE UPDATE ON tasks
					WHEN OLD.id='`+delegated.TargetTask.ID+`' BEGIN SELECT RAISE(ABORT,'injected target update failure'); END`); err != nil {
					t.Fatal(err)
				}
			case "target contract comment":
				if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER fail_delegation_contract_comment BEFORE INSERT ON task_comments
					WHEN NEW.task_id='`+delegated.TargetTask.ID+`' AND NEW.content='Delegated task contract was updated by the source project.'
					BEGIN SELECT RAISE(ABORT,'injected target comment failure'); END`); err != nil {
					t.Fatal(err)
				}
			case "target project nudge":
				if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER fail_delegation_contract_nudge BEFORE INSERT ON messages
					WHEN NEW.subject='Delegated task updated' BEGIN SELECT RAISE(ABORT,'injected target nudge failure'); END`); err != nil {
					t.Fatal(err)
				}
			}

			labels := []string{"os:windows"}
			title := "Rollback owner, events and both contract copies"
			if _, err := s.UpdateTaskDelegationContract(ctx, delegated.SourceTask.ProjectIdent, delegated.SourceTask.ID, TaskDelegationUpdate{
				Title: &title, Labels: labels,
			}, actor); err == nil {
				t.Fatal("injected late failure did not abort mirrored contract update")
			}
			afterSource, err := s.Task(ctx, delegated.SourceTask.ProjectIdent, delegated.SourceTask.ID)
			if err != nil {
				t.Fatal(err)
			}
			afterTarget, err := s.Task(ctx, delegated.TargetTask.ProjectIdent, delegated.TargetTask.ID)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(beforeSource.Task, afterSource.Task) || !reflect.DeepEqual(beforeTarget.Task, afterTarget.Task) {
				t.Fatalf("partial metadata/owner change escaped rollback:\nsource before=%+v\nsource after=%+v\ntarget before=%+v\ntarget after=%+v", beforeSource.Task, afterSource.Task, beforeTarget.Task, afterTarget.Task)
			}
			if after := delegationUpdateCounts(t, s); after != beforeCounts {
				t.Fatalf("partial comments/events/nudge escaped rollback: before=%+v after=%+v", beforeCounts, after)
			}
		})
	}
}

func TestSourceCommentAndDerivedClarificationRollbackTogether(t *testing.T) {
	s, ctx, parent, actor := delegationContractFixture(t)
	delegated, err := s.DelegateTask(ctx, delegationContractInput(parent.ID), actor)
	if err != nil {
		t.Fatal(err)
	}
	beforeSource, err := s.Task(ctx, delegated.SourceTask.ProjectIdent, delegated.SourceTask.ID)
	if err != nil {
		t.Fatal(err)
	}
	beforeTarget, err := s.Task(ctx, delegated.TargetTask.ProjectIdent, delegated.TargetTask.ID)
	if err != nil {
		t.Fatal(err)
	}
	beforeCounts := delegationUpdateCounts(t, s)
	if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER fail_delegated_clarification BEFORE INSERT ON task_comments
		WHEN NEW.task_id='`+delegated.TargetTask.ID+`' AND NEW.content LIKE 'Sender project %'
		BEGIN SELECT RAISE(ABORT,'injected derived clarification failure'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddTaskComment(ctx, delegated.SourceTask.ProjectIdent, delegated.SourceTask.ID, "source-agent", "agent", "must roll back with its mirror", nil, actor); err == nil {
		t.Fatal("derived clarification failure did not abort the original source comment")
	}
	afterSource, err := s.Task(ctx, delegated.SourceTask.ProjectIdent, delegated.SourceTask.ID)
	if err != nil {
		t.Fatal(err)
	}
	afterTarget, err := s.Task(ctx, delegated.TargetTask.ProjectIdent, delegated.TargetTask.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(beforeSource.Task, afterSource.Task) || !reflect.DeepEqual(beforeTarget.Task, afterTarget.Task) {
		t.Fatal("source or target task changed after derived clarification rollback")
	}
	if after := delegationUpdateCounts(t, s); after != beforeCounts {
		t.Fatalf("original comment or derived effects escaped rollback: before=%+v after=%+v", beforeCounts, after)
	}
}

type delegationUpdateEffectCounts struct {
	Events, Outbox, Comments, Messages int64
}

func delegationUpdateCounts(t *testing.T, s *Store) delegationUpdateEffectCounts {
	t.Helper()
	var counts delegationUpdateEffectCounts
	for _, row := range []struct {
		query string
		out   *int64
	}{
		{"SELECT COUNT(*) FROM task_events", &counts.Events},
		{"SELECT COUNT(*) FROM router_task_outbox", &counts.Outbox},
		{"SELECT COUNT(*) FROM task_comments", &counts.Comments},
		{"SELECT COUNT(*) FROM messages", &counts.Messages},
	} {
		if err := s.db.QueryRow(row.query).Scan(row.out); err != nil {
			t.Fatal(err)
		}
	}
	return counts
}

func TestTaskDelegationContractUpdateMirrorsMetadataAndNudgesTarget(t *testing.T) {
	s, ctx, actor, delegated := delegationUpdatesFixture(t)
	var err error
	title := "Revised plan (DELEGATED)"
	description := "Updated description"
	details := "Legacy details"
	specification := "Preferred specification"
	result, err := s.UpdateTaskDelegationContract(ctx, delegated.SourceTask.ProjectIdent, delegated.SourceTask.ID, TaskDelegationUpdate{
		Title: &title, Description: &description, Details: &details, Specification: &specification, Labels: []string{},
	}, actor)
	if err != nil {
		t.Fatal(err)
	}
	if result.SourceTask.Title != title || result.TargetTask.Title != "Revised plan" {
		t.Fatalf("unexpected mirrored titles source=%q target=%q", result.SourceTask.Title, result.TargetTask.Title)
	}
	if result.SourceTask.Description == nil || *result.SourceTask.Description != description || result.TargetTask.Description == nil || *result.TargetTask.Description != description {
		t.Fatalf("description not mirrored: source=%+v target=%+v", result.SourceTask.Description, result.TargetTask.Description)
	}
	if result.SourceTask.Details == nil || *result.SourceTask.Details != specification || result.TargetTask.Details == nil || *result.TargetTask.Details != specification {
		t.Fatalf("specification did not take precedence: source=%+v target=%+v", result.SourceTask.Details, result.TargetTask.Details)
	}
	if len(result.SourceTask.Labels) != 0 || len(result.TargetTask.Labels) != 0 || result.MessageID <= 0 {
		t.Fatalf("labels or nudge receipt incorrect: source=%v target=%v message=%d", result.SourceTask.Labels, result.TargetTask.Labels, result.MessageID)
	}

	var sourceComments, targetComments int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM task_comments WHERE task_id=? AND content=?", result.SourceTask.ID, "Delegated task contract was updated by the source project.").Scan(&sourceComments); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM task_comments WHERE task_id=? AND content=?", result.TargetTask.ID, "Delegated task contract was updated by the source project.").Scan(&targetComments); err != nil {
		t.Fatal(err)
	}
	if sourceComments != 1 || targetComments != 1 {
		t.Fatalf("contract notes missing: source=%d target=%d", sourceComments, targetComments)
	}
	var subject string
	if err := s.db.QueryRowContext(ctx, "SELECT subject FROM messages WHERE id=?", result.MessageID).Scan(&subject); err != nil || subject != "Delegated task updated" {
		t.Fatalf("wrong target nudge subject %q, err=%v", subject, err)
	}

	// Null text fields decode as absent in the source DTO, while [] explicitly
	// clears labels and nil labels serialize as JSON null.
	wire, err := json.Marshal(TaskDelegationUpdate{Labels: []string{}})
	if err != nil || !strings.Contains(string(wire), `"labels":[]`) {
		t.Fatalf("empty labels did not survive JSON encoding: %s err=%v", wire, err)
	}
	wire, err = json.Marshal(TaskDelegationUpdate{})
	if err != nil || !strings.Contains(string(wire), `"labels":null`) {
		t.Fatalf("nil labels must encode as source no-op null: %s err=%v", wire, err)
	}
	var nullUpdate TaskDelegationUpdate
	if err := json.Unmarshal([]byte(`{"description":null,"details":null,"specification":null,"labels":null}`), &nullUpdate); err != nil {
		t.Fatal(err)
	}
	if nullUpdate.Description != nil || nullUpdate.Details != nil || nullUpdate.Specification != nil || nullUpdate.Labels != nil {
		t.Fatalf("source null values must decode like absent fields: %+v", nullUpdate)
	}
	if _, err := s.UpdateTaskDelegationContract(ctx, result.SourceTask.ProjectIdent, result.SourceTask.ID, nullUpdate, actor); err != nil {
		t.Fatal(err)
	}
	unchanged, err := s.Task(ctx, result.TargetTask.ProjectIdent, result.TargetTask.ID)
	if err != nil || unchanged.Task.Description == nil || *unchanged.Task.Description != description || unchanged.Task.Details == nil || *unchanged.Task.Details != specification {
		t.Fatalf("absent/null-equivalent metadata unexpectedly cleared fields: %+v err=%v", unchanged, err)
	}
}

func TestTaskDelegationCommentMirroringIsAsymmetricAndNonrecursive(t *testing.T) {
	s, ctx, actor, delegated := delegationUpdatesFixture(t)
	var err error
	if _, err := s.AddTaskComment(ctx, delegated.SourceTask.ProjectIdent, delegated.SourceTask.ID, "source-user", "user", "please clarify", nil, nil); err != nil {
		t.Fatal(err)
	}
	targetComments, err := readTaskComments(ctx, s.db, delegated.TargetTask.ID, nil)
	if err != nil || !delegationUpdatesHasSystemComment(targetComments, "Sender project `tasks`, ticket `"+delegated.SourceTask.ID+"`:\n\nsource-user: please clarify") {
		t.Fatalf("source clarification was not mirrored as a target system comment: %+v err=%v", targetComments, err)
	}

	if _, err := s.AddTaskComment(ctx, delegated.TargetTask.ProjectIdent, delegated.TargetTask.ID, "target-agent", "agent", "progress update", nil, actor); err != nil {
		t.Fatal(err)
	}
	var sourceMirrorCount int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM task_comments WHERE task_id=? AND content LIKE '%New comment on delegated task%'", delegated.SourceTask.ID).Scan(&sourceMirrorCount); err != nil || sourceMirrorCount != 0 {
		t.Fatalf("target comment was duplicated onto source task: count=%d err=%v", sourceMirrorCount, err)
	}
	var nudgeCount int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM messages WHERE project_ident=? AND subject='Delegated task comment added' AND content LIKE '%target-agent: progress update%'", delegated.SourceTask.ProjectIdent).Scan(&nudgeCount); err != nil || nudgeCount != 1 {
		t.Fatalf("target comment did not nudge source project: count=%d err=%v", nudgeCount, err)
	}
	var before int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM task_comments WHERE task_id=?", delegated.TargetTask.ID).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddTaskComment(ctx, delegated.SourceTask.ProjectIdent, delegated.SourceTask.ID, "agent-gateway", "system", "system note", nil, nil); err != nil {
		t.Fatal(err)
	}
	var after int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM task_comments WHERE task_id=?", delegated.TargetTask.ID).Scan(&after); err != nil || after != before {
		t.Fatalf("system comment recursed to target: before=%d after=%d err=%v", before, after, err)
	}
}

func TestDelegationCommentCapsOnlyDerivedClarificationAtUTF8Boundary(t *testing.T) {
	s, ctx, _, delegated := delegationUpdatesFixture(t)
	const maxBytes = 65536
	content := strings.Repeat("x", maxBytes-4) + "💡"
	if len(content) != maxBytes {
		t.Fatalf("fixture content bytes=%d, want %d", len(content), maxBytes)
	}
	if _, err := s.AddTaskComment(ctx, delegated.SourceTask.ProjectIdent, delegated.SourceTask.ID, "source-user", "user", content, nil, nil); err != nil {
		t.Fatal(err)
	}
	sourceComments, err := readTaskComments(ctx, s.db, delegated.SourceTask.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	foundOriginal := false
	for _, comment := range sourceComments {
		if comment.Author == "source-user" {
			foundOriginal = comment.Content == content
		}
	}
	if !foundOriginal {
		t.Fatal("the original maximum-size comment was altered")
	}
	targetComments, err := readTaskComments(ctx, s.db, delegated.TargetTask.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	foundClarification := false
	for _, comment := range targetComments {
		if comment.AuthorType != "system" || !strings.HasPrefix(comment.Content, "Sender project ") {
			continue
		}
		foundClarification = true
		if len(comment.Content) > maxBytes || !utf8.ValidString(comment.Content) || !strings.HasSuffix(comment.Content, "\n…[truncated]") {
			t.Fatalf("derived clarification cap invalid: bytes=%d utf8=%t suffix=%t", len(comment.Content), utf8.ValidString(comment.Content), strings.HasSuffix(comment.Content, "\n…[truncated]"))
		}
	}
	if !foundClarification {
		t.Fatal("source comment did not create a target clarification")
	}

	if _, err := s.AddTaskComment(ctx, delegated.TargetTask.ProjectIdent, delegated.TargetTask.ID, "target-agent", "agent", content, nil, nil); err != nil {
		t.Fatal(err)
	}
	var nudge string
	if err := s.db.QueryRowContext(ctx, "SELECT content FROM messages WHERE project_ident=? AND subject='Delegated task comment added' ORDER BY id DESC LIMIT 1", delegated.SourceTask.ProjectIdent).Scan(&nudge); err != nil {
		t.Fatal(err)
	}
	if len(nudge) <= maxBytes || !strings.HasSuffix(nudge, "target-agent: "+content) || !utf8.ValidString(nudge) {
		t.Fatalf("target-to-source nudge was unexpectedly capped or corrupted: bytes=%d utf8=%t", len(nudge), utf8.ValidString(nudge))
	}
}

func TestChainedDelegationCommentAppliesBothRoleEffects(t *testing.T) {
	s, ctx, _, first := delegationUpdatesFixture(t)
	var err error
	if err := s.InsertProject(ctx, fixtureProject("third")); err != nil {
		t.Fatal(err)
	}
	downstream, err := s.InsertTask(ctx, TaskInsert{Project: "third", Title: "Follow-up", Reporter: "fixture"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO task_delegations(id,source_project_ident,source_task_id,target_project_ident,target_task_id,created_at)
		VALUES('chain-fixture','target',?,'third',?,0)`, first.TargetTask.ID, downstream.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddTaskComment(ctx, first.TargetTask.ProjectIdent, first.TargetTask.ID, "middle-agent", "agent", "shared update", nil, nil); err != nil {
		t.Fatal(err)
	}
	downstreamComments, err := readTaskComments(ctx, s.db, downstream.ID, nil)
	if err != nil || !delegationUpdatesHasSystemComment(downstreamComments, "Sender project `target`, ticket `"+first.TargetTask.ID+"`:\n\nmiddle-agent: shared update") {
		t.Fatalf("middle task source role did not clarify downstream target: %+v err=%v", downstreamComments, err)
	}
	var upstreamNudges int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM messages WHERE project_ident='tasks' AND subject='Delegated task comment added' AND content LIKE '%middle-agent: shared update%' ").Scan(&upstreamNudges); err != nil || upstreamNudges != 1 {
		t.Fatalf("middle task target role did not nudge upstream source: count=%d err=%v", upstreamNudges, err)
	}
}

func TestTaskDelegationContractOSChangeKeepsOwnerFenceAndReleasesIncompatibleOwner(t *testing.T) {
	s, ctx, actor, delegated := delegationUpdatesFixture(t)
	var err error
	labels := []string{"os:windows"}
	if _, err := s.UpdateTaskDelegationContract(ctx, delegated.SourceTask.ProjectIdent, delegated.SourceTask.ID, TaskDelegationUpdate{Labels: labels}, nil); !errors.Is(err, ErrTaskOwnership) {
		t.Fatalf("OS change without current source owner was accepted: %v", err)
	}
	result, err := s.UpdateTaskDelegationContract(ctx, delegated.SourceTask.ProjectIdent, delegated.SourceTask.ID, TaskDelegationUpdate{Labels: labels}, actor)
	if err != nil {
		t.Fatal(err)
	}
	if result.SourceTask.Status != "todo" || result.SourceTask.OwnerOrigin != nil || result.SourceTask.OwnerAgentID != nil || len(result.SourceTask.Labels) != 1 || result.SourceTask.Labels[0] != "os:windows" {
		t.Fatalf("incompatible source owner was not released with mirrored OS metadata: %+v", result.SourceTask)
	}
	comments, err := readTaskComments(ctx, s.db, result.SourceTask.ID, nil)
	if err != nil || !delegationUpdatesHasSystemComment(comments, "released the incompatible claim") {
		t.Fatalf("OS release explanation was not preserved: %+v err=%v", comments, err)
	}
}

func TestTaskDelegationUpdateAndCommentEffectsRollbackTogether(t *testing.T) {
	s, ctx, actor, delegated := delegationUpdatesFixture(t)
	var err error
	oldTitle := delegated.SourceTask.Title
	if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER reject_delegation_target_update BEFORE UPDATE ON tasks
		WHEN OLD.id='`+delegated.TargetTask.ID+`' BEGIN SELECT RAISE(ABORT,'fixture target update failure'); END`); err != nil {
		t.Fatal(err)
	}
	newTitle := "Should roll back"
	if _, err := s.UpdateTaskDelegationContract(ctx, delegated.SourceTask.ProjectIdent, delegated.SourceTask.ID, TaskDelegationUpdate{Title: &newTitle}, actor); err == nil {
		t.Fatal("target update failure did not abort contract mirroring")
	}
	source, err := s.Task(ctx, delegated.SourceTask.ProjectIdent, delegated.SourceTask.ID)
	if err != nil || source.Task.Title != oldTitle {
		t.Fatalf("source metadata escaped rollback: %+v err=%v", source, err)
	}
	if _, err := s.db.ExecContext(ctx, "DROP TRIGGER reject_delegation_target_update"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER reject_delegation_comment_nudge BEFORE INSERT ON messages
		WHEN NEW.subject='Delegated task comment added' BEGIN SELECT RAISE(ABORT,'fixture nudge failure'); END`); err != nil {
		t.Fatal(err)
	}
	var before int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM task_comments WHERE task_id=?", delegated.TargetTask.ID).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddTaskComment(ctx, delegated.TargetTask.ProjectIdent, delegated.TargetTask.ID, "target-agent", "agent", "rollback me", nil, actor); err == nil {
		t.Fatal("nudge failure did not abort target comment")
	}
	var after int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM task_comments WHERE task_id=?", delegated.TargetTask.ID).Scan(&after); err != nil || after != before {
		t.Fatalf("target comment escaped nudge rollback: before=%d after=%d err=%v", before, after, err)
	}
}

func delegationUpdatesFixture(t *testing.T) (*Store, context.Context, *agent.Origin, *TaskDelegationResult) {
	t.Helper()
	ctx := context.Background()
	s := taskStore(t)
	if err := s.InsertProject(ctx, fixtureProject("target")); err != nil {
		t.Fatal(err)
	}
	actor := taskActor()
	parent, err := s.InsertTask(ctx, TaskInsert{Project: "tasks", Title: "Parent", Reporter: "fixture"}, actor)
	if err != nil {
		t.Fatal(err)
	}
	delegated, err := s.DelegateTask(ctx, TaskDelegationInput{
		SourceProject: "tasks", TargetProject: "target", Title: "Delegated work", Reporter: "fixture", ParentID: &parent.ID,
	}, actor)
	if err != nil {
		t.Fatal(err)
	}
	return s, ctx, actor, delegated
}

func delegationUpdatesHasSystemComment(comments []TaskComment, fragment string) bool {
	for _, comment := range comments {
		if comment.AuthorType == "system" && strings.Contains(comment.Content, fragment) {
			return true
		}
	}
	return false
}
