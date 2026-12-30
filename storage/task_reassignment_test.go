package storage

import (
	"context"
	"encoding/json"
	"errors"

	"testing"
	"time"

	"github.com/nitecon/amux/auth"
	"github.com/nitecon/amux/worker/identity/agent"
)

func reassignmentFixture(t *testing.T, labels []string, now time.Time) (*Store, *Task, agent.Origin, TaskMachineTarget) {
	t.Helper()
	ctx := context.Background()
	s := taskStore(t)
	if _, err := s.db.ExecContext(ctx, "UPDATE projects SET kind='adhoc' WHERE ident='tasks'"); err != nil {
		t.Fatal(err)
	}
	actor := *taskActor()
	task, err := s.InsertTask(ctx, TaskInsert{Project: "tasks", Title: "Reassign", Reporter: "fixture"}, &actor)
	if err != nil {
		t.Fatal(err)
	}
	if len(labels) > 0 {
		if _, err := s.db.ExecContext(ctx, "UPDATE tasks SET labels=? WHERE id=?", `["os:windows"]`, task.ID); err != nil {
			t.Fatal(err)
		}
	}
	target := agent.Origin{SessionID: "cccccccc-cccc-4ccc-8ccc-cccccccccccc", InstanceID: "dddddddd-dddd-4ddd-8ddd-dddddddddddd", Provider: "codex", OS: "linux"}
	slot := 1
	registered, err := s.RegisterTarget(auth.WithEnrolledMachine(ctx, target.InstanceID), "tasks", TargetRegistration{Origin: target, Generation: "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee", Slot: &slot}, now)
	if err != nil {
		t.Fatal(err)
	}
	return s, task, actor, TaskMachineTarget{MachineID: registered.Agent.MachineID, Provider: target.Provider}
}

func TestTaskNudgeRoutesStalledWork(t *testing.T) {
	tests := []struct {
		name      string
		checkout  bool
		button    bool
		machine   bool
		queued    bool
		wantError bool
	}{
		{name: "button reports missing checkout", button: true, wantError: true},
		{name: "button requeues stalled execution", checkout: true, button: true},
		{name: "human comment requeues stalled execution", checkout: true},
		{name: "human comment preserves queued machine route", checkout: true, machine: true, queued: true},
		{name: "button preserves queued machine route", checkout: true, machine: true, queued: true, button: true},
		{name: "stalled recovery preserves machine and provider", checkout: true, machine: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, now := context.Background(), time.Now()
			s, task, _, target := reassignmentFixture(t, nil, now)
			var priorRoute string
			if tt.machine {
				assigned, err := s.AssignTaskFromUser(ctx, "tasks", task.ID, target, now)
				if err != nil {
					t.Fatal(err)
				}
				priorRoute = string(assigned.Routing)
			}
			host := "worker"
			if _, err := s.db.ExecContext(ctx, "UPDATE task_target_presence SET hostname=?", host); err != nil {
				t.Fatal(err)
			}
			if !tt.queued {
				if _, err := s.db.ExecContext(ctx, "UPDATE tasks SET status='stalled' WHERE id=?", task.ID); err != nil {
					t.Fatal(err)
				}
			}
			directory, err := s.TargetDirectory(ctx, "tasks", now)
			if err != nil || len(directory.Targets) != 1 {
				t.Fatalf("target directory: %+v %v", directory, err)
			}
			origin := directory.Targets[0].Target.Origin
			activity := now.UnixMilli()
			if _, err := s.ReportPresence(ctx, PresenceReport{Source: "worker/1", Sequence: 1, Agents: []PresenceAgent{
				{ProjectIdent: "tasks", Origin: origin, Hostname: &host, AutoAssign: true, ExecutionIdle: true, LastActivityAt: &activity},
			}}, now); err != nil {
				t.Fatal(err)
			}
			if tt.checkout {
				if err := s.ReportMachineCheckouts(ctx, MachineCheckoutReport{Hostname: host, Checkouts: []CheckoutReportItem{{Project: "tasks"}}}, now); err != nil {
					t.Fatal(err)
				}
			}
			if tt.button {
				_, err = s.NudgeTask(ctx, "tasks", task.ID)
			} else {
				_, err = s.AddTaskComment(ctx, "tasks", task.ID, "user", "user", "Please continue", nil, nil)
			}
			if tt.wantError {
				if !errors.Is(err, ErrProjectNotCheckedOut) {
					t.Errorf("NudgeTask error\n Recv: %v\n Want missing checkout", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			detail, err := s.Task(ctx, "tasks", task.ID)
			if err != nil {
				t.Fatal(err)
			}
			var route TaskRouting
			if err := json.Unmarshal(detail.Task.Routing, &route); err != nil {
				t.Fatal(err)
			}
			if tt.queued && string(detail.Task.Routing) != priorRoute {
				t.Errorf("queued route\n Recv: %s\n Want %s", detail.Task.Routing, priorRoute)
			}
			if tt.machine && (route.Mode != "machine" || route.Target == nil || *route.Target != target) {
				t.Errorf("machine route\n Recv: %+v\n Want %+v", route, target)
			}
			if detail.Task.Status != "todo" || (!tt.queued && !route.RequireCheckout) || (!tt.machine && route.Mode != "auto") {
				t.Errorf("routed task\n Recv: %s %+v\n Want queued with requested routing", detail.Task.Status, route)
			}
			event := notifierCause(t, s, "task.commented", `{"comment":{"task_id":"`+task.ID+`","author_type":"user"}}`)
			if err := s.ReconcileRouterAssignmentsWithRegistry(ctx, notifierRegistry(t), event); err != nil {
				t.Fatal(err)
			}
			detail, err = s.Task(ctx, "tasks", task.ID)
			if err != nil || detail.Task.OwnerOrigin == nil || *detail.Task.OwnerOrigin != origin {
				t.Errorf("assigned owner\n Recv: %+v, %v\n Want %+v", detail, err, origin)
			}
		})
	}
}

func TestReassignTaskRequiresExactOwnerAndLiveCompatibleTarget(t *testing.T) {
	ctx := context.Background()
	now := time.UnixMilli(1_800_000_000_000)
	s, task, actor, target := reassignmentFixture(t, nil, now)
	foreign := actor
	foreign.InstanceID = "ffffffff-ffff-4fff-8fff-ffffffffffff"
	if _, err := s.ReassignTask(ctx, "tasks", task.ID, foreign, target, now); !errors.Is(err, ErrTaskOwnership) {
		t.Fatalf("non-owner reassignment error=%v", err)
	}
	if _, err := s.ReassignTask(ctx, "tasks", task.ID, actor, target, now.Add(time.Duration(targetRegistrationLease)*time.Millisecond+time.Millisecond)); !errors.Is(err, ErrTaskConflict) {
		t.Fatalf("stale target reassignment error=%v", err)
	}
	if _, err := s.CreateConversation(ctx, "tasks", task.ID, &actor); err != nil {
		t.Fatal(err)
	}
	directory, err := s.TargetDirectory(ctx, "tasks", now)
	if err != nil || len(directory.Targets) != 1 {
		t.Fatalf("initial target directory: %+v, %v", directory, err)
	}
	old := directory.Targets[0]
	report := func(origin agent.Origin, sequence int64, at time.Time) {
		t.Helper()
		activity := at.UnixMilli()
		if _, err := s.ReportPresence(ctx, PresenceReport{Source: "target/1", Sequence: sequence,
			Agents: []PresenceAgent{{ProjectIdent: "tasks", Origin: origin, AutoAssign: true, ExecutionIdle: true, LastActivityAt: &activity}}},
			at); err != nil {
			t.Fatal(err)
		}
	}
	report(old.Target.Origin, 1, now)
	directory, err = s.TargetDirectory(ctx, "tasks", now)
	if err != nil || len(directory.Machines) != 1 || directory.Machines[0].Target != target || directory.Machines[0].FreeSlots != DefaultMaxTaskAgents {
		t.Fatalf("machine capacity: %+v, %v", directory.Machines, err)
	}

	next := enrolledOrigin()
	next.Provider, next.OS = target.Provider, old.Target.Origin.OS
	nextTime := now.Add(time.Second)
	slot := old.Agent.Slot
	registered, err := s.RegisterTarget(auth.WithEnrolledMachine(ctx, target.MachineID), "tasks",
		TargetRegistration{Origin: next, Generation: next.InstanceID, Slot: &slot}, nextTime)
	if err != nil || registered.Agent.ID == old.Agent.ID {
		t.Fatalf("replacement slot: %+v, %v", registered, err)
	}
	assigned, err := s.ReassignTask(ctx, "tasks", task.ID, actor, target, nextTime)
	if err != nil || assigned.OwnerOrigin != nil {
		t.Fatalf("exact owner reassignment: %v", err)
	}
	var routing TaskRouting
	if err := json.Unmarshal(assigned.Routing, &routing); err != nil || routing.Mode != "machine" || routing.Target == nil || *routing.Target != target {
		t.Fatalf("reservation route: %+v, %v", routing, err)
	}
	thread, err := s.Conversation(ctx, "tasks", task.ID)
	if err != nil || !thread.Revoked {
		t.Fatalf("previous conversation must be fenced while queued: %+v, %v", thread, err)
	}
	report(next, 2, nextTime)
	if err := s.ReconcileAssignments(ctx, nextTime); err != nil {
		t.Fatal(err)
	}
	detail, err := s.Task(ctx, "tasks", task.ID)
	if err != nil || detail.Task.OwnerOrigin == nil || *detail.Task.OwnerOrigin != next {
		t.Fatalf("replacement owner: %+v, %v", detail, err)
	}
	run, err := s.AdoptWorkerTask(auth.WithEnrolledMachine(ctx, target.MachineID), "tasks", task.ID, &next, nil, target.MachineID)
	if err != nil || run == nil || run.Conversation.Revoked || run.Conversation.Owner != next || run.Conversation.ID != thread.ID {
		t.Fatalf("replacement adoption: %+v, %v", run, err)
	}
}

func TestReassignTaskRejectsManagedDispatchAndOSMismatch(t *testing.T) {
	ctx := context.Background()
	now := time.UnixMilli(1_800_000_000_000)
	s, task, actor, target := reassignmentFixture(t, []string{"os:windows"}, now)
	if _, err := s.ReassignTask(ctx, "tasks", task.ID, actor, target, now); !errors.Is(err, ErrTaskConflict) {
		t.Fatalf("OS mismatch reassignment error=%v", err)
	}
	if _, err := s.db.ExecContext(ctx, "UPDATE tasks SET labels=? WHERE id=?", `["os:plan9"]`, task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReassignTask(ctx, "tasks", task.ID, actor, target, now); !errors.Is(err, ErrTaskConflict) {
		t.Fatalf("invalid stored OS label reassignment error=%v", err)
	}
	if _, err := s.db.ExecContext(ctx, `CREATE TABLE task_dispatches(task_id TEXT PRIMARY KEY); INSERT INTO task_dispatches VALUES(?)`, task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReassignTask(ctx, "tasks", task.ID, actor, target, now); !errors.Is(err, ErrTaskConflict) {
		t.Fatalf("managed dispatch reassignment error=%v", err)
	}
}

func TestUserReviewCommentRequeuesForLivePreviousAgent(t *testing.T) {
	ctx := context.Background()
	for _, live := range []bool{true, false} {
		t.Run(map[bool]string{true: "live prior session", false: "expired prior session"}[live], func(t *testing.T) {
			now := time.Now()
			s, task, actor, _ := reassignmentFixture(t, nil, now)
			if _, err := s.UpdateTaskWorkflow(ctx, "tasks", task.ID, TaskWorkflowUpdate{
				Status: "user_review", ReviewAction: ptr("Choose the option"), Changeset: []byte("null"),
			}, &actor); err != nil {
				t.Fatal(err)
			}
			prior := actor
			prior.InstanceID = "ffffffff-ffff-4fff-8fff-ffffffffffff"
			seen := now
			if !live {
				seen = now.Add(-5 * time.Minute)
			}
			registered, err := s.RegisterTarget(ctx, "tasks", TargetRegistration{Origin: prior, Generation: prior.InstanceID}, seen)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.AddTaskComment(ctx, "tasks", task.ID, actor.SessionID, "agent", "Still waiting", nil, &actor); err != nil {
				t.Fatal(err)
			}
			detail, err := s.Task(ctx, "tasks", task.ID)
			if err != nil || detail.Task.Status != "user_review" {
				t.Fatalf("agent comment changed review state: %+v, %v", detail, err)
			}
			comment, err := s.AddTaskComment(ctx, "tasks", task.ID, "user", "user", "Use the first option", nil, nil)
			if err != nil || comment == nil {
				t.Fatalf("user reply: %+v, %v", comment, err)
			}
			detail, err = s.Task(ctx, "tasks", task.ID)
			if err != nil || detail.Task.Status != "todo" || detail.Task.ReviewAction != nil || detail.Task.StartedAt != nil {
				t.Fatalf("user reply did not requeue task: %+v, %v", detail, err)
			}
			var routing sessionTaskRouting
			if err := json.Unmarshal(detail.Task.Routing, &routing); err != nil {
				t.Fatal(err)
			}
			if !live {
				if detail.Task.OwnerOrigin != nil || routing.Mode != "auto" {
					t.Fatalf("expired agent blocked automatic assignment: %+v", detail.Task)
				}
				return
			}
			if detail.Task.OwnerOrigin == nil || *detail.Task.OwnerOrigin != prior || routing.Mode != "session" || routing.Target == nil || *routing.Target != registered.Target {
				t.Fatalf("live agent was not preferred: %+v", detail.Task)
			}
			assignment, err := s.AdoptWorkerTask(ctx, "tasks", task.ID, &prior, nil, "")
			if err != nil || assignment == nil || assignment.Task.Status != "in_progress" {
				t.Fatalf("previous agent could not adopt reply: %+v, %v", assignment, err)
			}
		})
	}
}

func TestUserReviewResumeReturnsToParkedTaskAgent(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name     string
		poolLive bool
		comment  bool
		want     bool
	}{
		{name: "user reply with live pool", poolLive: true, comment: true, want: true},
		{name: "resume with live pool", poolLive: true, want: true},
		{name: "user reply after pool left", comment: true},
		{name: "resume after pool left"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			now := time.Now()
			s, task, actor, _ := reassignmentFixture(t, nil, now)
			registered, err := s.RegisterTarget(ctx, "tasks", TargetRegistration{Origin: actor, Generation: actor.InstanceID}, now.Add(-10*time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.UpdateTaskWorkflow(ctx, "tasks", task.ID, TaskWorkflowUpdate{
				Status: "user_review", ReviewAction: ptr("Choose the option"), Changeset: []byte("null"),
			}, &actor); err != nil {
				t.Fatal(err)
			}
			// The slot ran the task as actor and now offers a new session.
			next := agent.Origin{SessionID: "99999999-9999-4999-8999-999999999999", InstanceID: "88888888-8888-4888-8888-888888888888", Provider: actor.Provider, OS: actor.OS}
			reports := []struct {
				agents []PresenceAgent
				at     time.Time
			}{
				{agents: []PresenceAgent{{ProjectIdent: "tasks", Origin: actor, Busy: true}}, at: now.Add(-10 * time.Minute)},
				{agents: []PresenceAgent{{ProjectIdent: "tasks", Origin: next, AutoAssign: true}}, at: now},
			}
			if !tt.poolLive {
				reports[1].agents = nil
			}
			for i, report := range reports {
				if ok, err := s.ReportPresence(ctx, PresenceReport{Source: "pool/slot-1", Sequence: int64(i + 1), Agents: report.agents}, report.at); err != nil || !ok {
					t.Fatalf("presence report %d: %v, %v", i, ok, err)
				}
			}
			if tt.comment {
				_, err = s.AddTaskComment(ctx, "tasks", task.ID, "user", "user", "Use the first option", nil, nil)
			} else {
				_, err = s.UpdateTaskWorkflow(ctx, "tasks", task.ID, TaskWorkflowUpdate{Status: "todo", Policy: TaskTransitionPolicy{HumanRequest: true}}, nil)
			}
			if err != nil {
				t.Fatal(err)
			}
			detail, err := s.Task(ctx, "tasks", task.ID)
			if err != nil || detail.Task.Status != "todo" {
				t.Fatalf("task was not queued again: %+v, %v", detail, err)
			}
			var routing sessionTaskRouting
			if err := json.Unmarshal(detail.Task.Routing, &routing); err != nil {
				t.Fatal(err)
			}
			got := detail.Task.OwnerOrigin != nil && *detail.Task.OwnerOrigin == actor && routing.Mode == "session" && routing.Target != nil && *routing.Target == registered.Target
			if got != tt.want || (!tt.want && (detail.Task.OwnerOrigin != nil || routing.Mode != "auto")) {
				t.Errorf("reserved for parked task agent\n Recv: %#v %s\n Want %#v", detail.Task.OwnerOrigin, detail.Task.Routing, tt.want)
			}
		})
	}
}

func TestAssignTaskKeepsAScheduledTaskOnItsMachine(t *testing.T) {
	tests := []struct {
		name      string
		scheduled string
		machine   string
		wantErr   error
		want      string
	}{
		{name: "another machine is refused", scheduled: "Defcon1", machine: "Defcon2", wantErr: ErrTaskConflict},
		{name: "the scheduled machine keeps the hostname", scheduled: "Defcon1", machine: "defcon1", want: "Defcon1"},
		{name: "task without a scheduled machine", machine: "Defcon2"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			now := time.UnixMilli(1_800_000_000_000)
			s, task, _, target := reassignmentFixture(t, nil, now)
			if _, err := s.db.ExecContext(ctx, "UPDATE task_target_presence SET hostname=?", tt.machine); err != nil {
				t.Fatal(err)
			}
			before, _ := json.Marshal(TaskRouting{Mode: "auto", Hostname: tt.scheduled})
			if _, err := s.db.ExecContext(ctx, "UPDATE tasks SET routing_json=? WHERE id=?", string(before), task.ID); err != nil {
				t.Fatal(err)
			}
			_, err := s.AssignTaskFromUser(ctx, "tasks", task.ID, target, now)
			got, readErr := s.Task(ctx, "tasks", task.ID)
			if readErr != nil {
				t.Fatal(readErr)
			}
			var route TaskRouting
			_ = json.Unmarshal(got.Task.Routing, &route)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) || string(got.Task.Routing) != string(before) {
					t.Errorf("AssignTaskFromUser to %s\n Recv: %v, routing %s\n Want %v, routing %s", tt.machine, err, got.Task.Routing, tt.wantErr, before)
				}
				return
			}
			if err != nil || route.Mode != "machine" || route.Target == nil || *route.Target != target || route.Hostname != tt.want {
				t.Errorf("AssignTaskFromUser to %s\n Recv: %v, routing %s\n Want machine route with hostname %q", tt.machine, err, got.Task.Routing, tt.want)
			}
		})
	}
}

func TestUserReviewResumeKeepsAScheduledTaskOnItsMachine(t *testing.T) {
	tests := []struct {
		name     string
		hostname string
		reserved bool
	}{
		{name: "previous agent now registered on another machine is not reserved", hostname: "Defcon2", reserved: false},
		{name: "previous agent on the scheduled machine is reserved", hostname: "defcon1", reserved: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			now := time.Now()
			s, task, actor, _ := reassignmentFixture(t, nil, now)
			if _, err := s.UpdateTaskWorkflow(ctx, "tasks", task.ID, TaskWorkflowUpdate{
				Status: "user_review", ReviewAction: ptr("Choose the option"), Changeset: []byte("null"),
			}, &actor); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.ExecContext(ctx, `UPDATE tasks SET routing_json='{"mode":"auto","hostname":"Defcon1"}' WHERE id=?`, task.ID); err != nil {
				t.Fatal(err)
			}
			prior := actor
			prior.InstanceID = "ffffffff-ffff-4fff-8fff-ffffffffffff"
			if _, err := s.RegisterTarget(ctx, "tasks", TargetRegistration{Origin: prior, Generation: prior.InstanceID, Hostname: &tt.hostname}, now); err != nil {
				t.Fatal(err)
			}
			if _, err := s.AddTaskComment(ctx, "tasks", task.ID, "user", "user", "Use the first option", nil, nil); err != nil {
				t.Fatal(err)
			}
			detail, err := s.Task(ctx, "tasks", task.ID)
			if err != nil || detail.Task.Status != "todo" {
				t.Fatalf("user reply did not requeue task: %+v, %v", detail, err)
			}
			var routing sessionTaskRouting
			if err := json.Unmarshal(detail.Task.Routing, &routing); err != nil {
				t.Fatal(err)
			}
			wantMode := map[bool]string{true: "session", false: "auto"}[tt.reserved]
			if (detail.Task.OwnerOrigin != nil) != tt.reserved || routing.Mode != wantMode || routing.Hostname != "Defcon1" {
				t.Errorf("resume with the previous agent on %s\n Recv: owner %+v, routing %s\n Want reserved=%v, mode %s, hostname Defcon1", tt.hostname, detail.Task.OwnerOrigin, detail.Task.Routing, tt.reserved, wantMode)
			}
		})
	}
}
