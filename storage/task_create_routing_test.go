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

func TestInsertTaskPersistsCreationRoutingAndAuditAtomically(t *testing.T) {
	s := taskStore(t)
	ctx := context.Background()
	if _, err := s.db.ExecContext(ctx, "UPDATE projects SET kind='adhoc',canonical_remote=NULL WHERE ident='tasks'"); err != nil {
		t.Fatal(err)
	}
	other := "other"
	otherProject := fixtureProject(other)
	otherProject.Kind = "adhoc"
	if err := s.InsertProject(ctx, otherProject); err != nil {
		t.Fatal(err)
	}

	for _, mode := range []string{"auto", "unassigned", "broadcast"} {
		t.Run(mode, func(t *testing.T) {
			input := TaskInsert{Project: "tasks", Title: mode, Reporter: "user"}
			if mode != "auto" {
				input.Routing = &TaskRouting{Mode: mode}
			}
			task, err := s.InsertTask(ctx, input, nil)
			if err != nil {
				t.Fatal(err)
			}
			if task.Status != "todo" || task.OwnerOrigin != nil || task.OwnerAgentID != nil || task.StartedAt != nil {
				t.Fatalf("created task acquired unintended ownership: %+v", task)
			}
			var route TaskRouting
			if err := json.Unmarshal(task.Routing, &route); err != nil || route.Mode != mode || route.Target != nil {
				t.Fatalf("routing=%s parsed=%+v err=%v", task.Routing, route, err)
			}
			taskID := task.ID
			events, err := s.TaskEvents(ctx, EventQuery{TaskID: &taskID})
			if err != nil || len(events) != 1 || events[0].Kind != "task_created" || events[0].Origin != nil {
				t.Fatalf("human creation event=%+v err=%v", events, err)
			}
			var snapshot Task
			if err := json.Unmarshal(events[0].Task, &snapshot); err != nil || snapshot.ID != task.ID || string(snapshot.Routing) != string(task.Routing) {
				t.Fatalf("creation event snapshot=%+v err=%v", snapshot, err)
			}
		})
	}

	targetOrigin := agent.Origin{SessionID: "cccccccc-cccc-4ccc-8ccc-cccccccccccc", InstanceID: "dddddddd-dddd-4ddd-8ddd-dddddddddddd", Provider: "claude", OS: "windows"}
	slot := 1
	const generation = "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"
	if _, err := s.RegisterTarget(auth.WithEnrolledMachine(ctx, generation), "tasks", TargetRegistration{Origin: targetOrigin, Generation: generation, Slot: &slot}, time.Now()); err != nil {
		t.Fatal(err)
	}
	target := TaskMachineTarget{MachineID: generation, Provider: targetOrigin.Provider}
	routed, err := s.InsertTask(ctx, TaskInsert{Project: "tasks", Title: "Exact route", Reporter: "user", Routing: &TaskRouting{Mode: "machine", Target: &target}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if routed.Status != "todo" || routed.StartedAt != nil || routed.OwnerAgentID != nil || routed.OwnerOrigin != nil {
		t.Fatalf("exact route owner/status=%+v", routed)
	}
	var route TaskRouting
	if err := json.Unmarshal(routed.Routing, &route); err != nil || route.Mode != "machine" || route.Target == nil || *route.Target != target {
		t.Fatalf("exact route=%s parsed=%+v err=%v", routed.Routing, route, err)
	}
	routedID := routed.ID
	events, err := s.TaskEvents(ctx, EventQuery{TaskID: &routedID})
	if err != nil || len(events) != 1 || events[0].Origin != nil {
		t.Fatalf("routed human create event=%+v err=%v", events, err)
	}
	var snapshot Task
	if err := json.Unmarshal(events[0].Task, &snapshot); err != nil || snapshot.OwnerOrigin != nil || string(snapshot.Routing) != string(routed.Routing) {
		t.Fatalf("routed create event snapshot=%+v err=%v", snapshot, err)
	}
}

func TestInsertTaskRejectsInvalidCreationRoutingWithoutPartialTaskOrEvent(t *testing.T) {
	s := taskStore(t)
	ctx := context.Background()
	if _, err := s.db.ExecContext(ctx, "UPDATE projects SET kind='adhoc',canonical_remote=NULL WHERE ident='tasks'"); err != nil {
		t.Fatal(err)
	}
	targetOrigin := agent.Origin{SessionID: "cccccccc-cccc-4ccc-8ccc-cccccccccccc", InstanceID: "dddddddd-dddd-4ddd-8ddd-dddddddddddd", Provider: "claude", OS: "linux"}
	slot := 1
	const generation = "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"
	if _, err := s.RegisterTarget(auth.WithEnrolledMachine(ctx, generation), "tasks", TargetRegistration{Origin: targetOrigin, Generation: generation, Slot: &slot}, time.Now()); err != nil {
		t.Fatal(err)
	}
	otherProject := fixtureProject("other")
	otherProject.Kind = "adhoc"
	if err := s.InsertProject(ctx, otherProject); err != nil {
		t.Fatal(err)
	}
	wrongProjectOrigin := agent.Origin{SessionID: "99999999-9999-4999-8999-999999999999", InstanceID: "88888888-8888-4888-8888-888888888888", Provider: "codex", OS: "linux"}
	if _, err := s.RegisterTarget(auth.WithEnrolledMachine(ctx, generation), "other", TargetRegistration{Origin: wrongProjectOrigin, Generation: generation, Slot: &slot}, time.Now()); err != nil {
		t.Fatal(err)
	}
	stale := TaskMachineTarget{MachineID: "ffffffff-ffff-4fff-8fff-ffffffffffff", Provider: targetOrigin.Provider}
	wrongOS := TaskMachineTarget{MachineID: generation, Provider: targetOrigin.Provider}
	wrongProject := TaskMachineTarget{MachineID: generation, Provider: wrongProjectOrigin.Provider}
	for _, test := range []struct {
		name    string
		routing *TaskRouting
		labels  []string
	}{
		{name: "unknown mode", routing: &TaskRouting{Mode: "manual"}},
		{name: "unassigned cannot carry target", routing: &TaskRouting{Mode: "unassigned", Target: &stale}},
		{name: "machine requires target", routing: &TaskRouting{Mode: "machine"}},
		{name: "unknown machine", routing: &TaskRouting{Mode: "machine", Target: &stale}},
		{name: "target registered to another project", routing: &TaskRouting{Mode: "machine", Target: &wrongProject}},
		{name: "target OS mismatch", routing: &TaskRouting{Mode: "machine", Target: &wrongOS}, labels: []string{"os:windows"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := s.InsertTask(ctx, TaskInsert{Project: "tasks", Title: test.name, Reporter: "user", Labels: test.labels, Routing: test.routing}, nil)
			if err == nil {
				t.Fatal("invalid routed task was accepted")
			}
			if test.name == "unknown machine" || test.name == "target OS mismatch" {
				if !errors.Is(err, ErrTaskConflict) {
					t.Fatalf("target validation error=%v, want conflict", err)
				}
			}
			var tasks, created int
			if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM tasks WHERE title=?", test.name).Scan(&tasks); err != nil {
				t.Fatal(err)
			}
			if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM task_events WHERE kind='task_created' AND json_extract(task_json,'$.title')=?", test.name).Scan(&created); err != nil {
				t.Fatal(err)
			}
			if tasks != 0 || created != 0 {
				t.Fatalf("failed create left tasks=%d creation events=%d", tasks, created)
			}
		})
	}
}

func TestInsertTaskCanonicalRemoteBindingIsCheckedAgainstTransactionalProject(t *testing.T) {
	s := taskStore(t)
	ctx := context.Background()
	if _, err := s.db.ExecContext(ctx, "UPDATE projects SET kind='repo',canonical_remote='github.com/acme/tasks' WHERE ident='tasks'"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertTask(ctx, TaskInsert{Project: "tasks", Title: "Auto without remote", Reporter: "user"}, nil); err != nil {
		t.Fatalf("auto creation without canonical remote regressed: %v", err)
	}
	if _, err := s.InsertTask(ctx, TaskInsert{
		Project: "tasks", Title: "Explicit without remote", Reporter: "user", Routing: &TaskRouting{Mode: "unassigned"},
	}, nil); !errors.Is(err, ErrTargetBinding) {
		t.Fatalf("explicit repo routing without remote error=%v, want binding conflict", err)
	}
	if tasks, events := countCreatedTaskState(t, s, "Explicit without remote"); tasks != 0 || events != 0 {
		t.Fatalf("rejected explicit create mutated state: tasks=%d events=%d", tasks, events)
	}
	validAlias := "git@github.com:acme/tasks.git"
	created, err := s.InsertTask(ctx, TaskInsert{
		Project: "tasks", Title: "Bound create", Reporter: "user", CanonicalRemote: &validAlias,
	}, nil)
	if err != nil {
		t.Fatalf("equivalent canonical remote rejected: %v", err)
	}
	if created.ID == "" {
		t.Fatal("bound create returned no task")
	}

	assertRejectedWithoutMutation := func(title, supplied string) {
		t.Helper()
		beforeTasks, beforeEvents := countCreatedTaskState(t, s, title)
		_, err := s.InsertTask(ctx, TaskInsert{
			Project: "tasks", Title: title, Reporter: "user", CanonicalRemote: &supplied,
		}, nil)
		if !errors.Is(err, ErrTargetBinding) {
			t.Fatalf("canonical remote %q error=%v, want binding conflict", supplied, err)
		}
		afterTasks, afterEvents := countCreatedTaskState(t, s, title)
		if afterTasks != beforeTasks || afterEvents != beforeEvents {
			t.Fatalf("rejected create mutated state: tasks %d->%d events %d->%d", beforeTasks, afterTasks, beforeEvents, afterEvents)
		}
	}

	assertRejectedWithoutMutation("Wrong repository", "github.com/other/tasks")
	if _, err := s.db.ExecContext(ctx, "UPDATE projects SET canonical_remote='github.com/acme/rebound' WHERE ident='tasks'"); err != nil {
		t.Fatal(err)
	}
	assertRejectedWithoutMutation("Rebound repository", validAlias)
}

func countCreatedTaskState(t *testing.T, s *Store, title string) (int, int) {
	t.Helper()
	var tasks, events int
	ctx := context.Background()
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM tasks WHERE title=?", title).Scan(&tasks); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM task_events WHERE kind='task_created' AND json_extract(task_json,'$.title')=?", title).Scan(&events); err != nil {
		t.Fatal(err)
	}
	return tasks, events
}

func TestOnRoutedMachineLimitsATaskToItsScheduleMachine(t *testing.T) {
	host := func(name string) *string { return &name }
	tests := []struct {
		name     string
		routing  string
		hostname *string
		want     bool
	}{
		{name: "no machine named", routing: `{"mode":"auto"}`, hostname: host("alpha"), want: true},
		{name: "named machine in another case", routing: `{"mode":"auto","hostname":"Alpha"}`, hostname: host(" ALPHA "), want: true},
		{name: "another machine", routing: `{"mode":"auto","hostname":"alpha"}`, hostname: host("beta"), want: false},
		{name: "session without a hostname", routing: `{"mode":"auto","hostname":"alpha"}`, want: false},
		{name: "session reservation keeps the machine", routing: `{"mode":"session","hostname":"alpha"}`, hostname: host("beta"), want: false},
		{name: "unreadable routing", routing: `{`, hostname: host("beta"), want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := onRoutedMachine(json.RawMessage(tt.routing), tt.hostname); got != tt.want {
				t.Errorf("onRoutedMachine(%s)\n Recv: %#v\n Want %#v", tt.routing, got, tt.want)
			}
		})
	}
}

func TestCallerCreatedTaskCarriesNoRoutingHostname(t *testing.T) {
	tests := []struct {
		name    string
		routing *TaskRouting
		want    string
	}{
		{name: "automatic route with a hostname", routing: &TaskRouting{Mode: "auto", Hostname: "alpha"}, want: `{"mode":"auto"}`},
		{name: "automatic route", routing: &TaskRouting{Mode: "auto"}, want: `{"mode":"auto"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := taskStore(t)
			task, err := s.InsertTask(context.Background(), TaskInsert{Project: "tasks", Title: "Routed", Reporter: "user", Routing: tt.routing}, nil)
			if err != nil || string(task.Routing) != tt.want {
				t.Errorf("InsertTask(%+v)\n Recv: %s, %v\n Want %s", tt.routing, task.Routing, err, tt.want)
			}
		})
	}
}

// Every reset to automatic routing (provider release, reopen, OS change,
// delegation and review requeue) writes this expression.
func TestAutoRoutingSQLKeepsTheScheduledMachine(t *testing.T) {
	tests := []struct {
		name    string
		routing string
		want    string
	}{
		{name: "automatic route", routing: `{"mode":"auto"}`, want: `{"mode":"auto"}`},
		{name: "automatic route on a scheduled machine", routing: `{"mode":"auto","hostname":"Defcon1"}`, want: `{"mode":"auto","hostname":"Defcon1"}`},
		{name: "session reservation on a scheduled machine", routing: `{"mode":"session","target":{"origin":{"session_id":"s"}},"hostname":"Defcon1"}`, want: `{"mode":"auto","hostname":"Defcon1"}`},
		{name: "machine route on a scheduled machine", routing: `{"mode":"machine","target":{"machine_id":"m","provider":"codex"},"hostname":"Defcon1"}`, want: `{"mode":"auto","hostname":"Defcon1"}`},
		{name: "machine route without a schedule", routing: `{"mode":"machine","target":{"machine_id":"m","provider":"codex"}}`, want: `{"mode":"auto"}`},
		{name: "empty hostname", routing: `{"mode":"auto","hostname":""}`, want: `{"mode":"auto"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := taskStore(t)
			ctx := context.Background()
			task := makeTask(t, s, nil)
			if _, err := s.db.ExecContext(ctx, "UPDATE tasks SET routing_json=? WHERE id=?", tt.routing, task.ID); err != nil {
				t.Fatal(err)
			}
			var got string
			if _, err := s.db.ExecContext(ctx, "UPDATE tasks SET routing_json="+autoRoutingSQL+" WHERE id=?", task.ID); err != nil {
				t.Fatal(err)
			}
			if err := s.db.QueryRowContext(ctx, "SELECT routing_json FROM tasks WHERE id=?", task.ID).Scan(&got); err != nil || got != tt.want {
				t.Errorf("autoRoutingSQL over %s\n Recv: %s, %v\n Want %s", tt.routing, got, err, tt.want)
			}
		})
	}
}
