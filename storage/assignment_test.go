package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/nitecon/amux/auth"
	"github.com/nitecon/amux/worker/identity/agent"
)

func assignmentOrigin(session, instance, provider, os string) agent.Origin {
	return agent.Origin{SessionID: session, InstanceID: instance, Provider: provider, OS: os}
}

func reportAssignmentPresence(t *testing.T, s *Store, now time.Time, source string, sequence int64, agents ...PresenceAgent) {
	t.Helper()
	ok, err := s.ReportPresence(context.Background(), PresenceReport{Source: source, Sequence: sequence, Agents: agents}, now)
	if err != nil || !ok {
		t.Fatalf("report presence: accepted=%v err=%v", ok, err)
	}
}

func idleAssignmentAgent(project string, origin agent.Origin, now time.Time) PresenceAgent {
	activity := now.Add(-time.Duration(presenceIdleAfter) * time.Millisecond).UnixMilli()
	return PresenceAgent{ProjectIdent: project, Origin: origin, AutoAssign: true, LastActivityAt: &activity}
}

func setTaskCreatedAt(t *testing.T, s *Store, task *Task, at int64) {
	t.Helper()
	if _, err := s.db.ExecContext(context.Background(), "UPDATE tasks SET created_at=? WHERE id=?", at, task.ID); err != nil {
		t.Fatal(err)
	}
}

func TestReconcileAssignmentsUsesFIFOAcrossSessions(t *testing.T) {
	s := taskStore(t)
	ctx := context.Background()
	now := time.UnixMilli(1_800_000_000_000)
	first := makeTask(t, s, nil)
	second, err := s.InsertTask(ctx, TaskInsert{Project: "tasks", Title: "Second", Reporter: "fixture"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	setTaskCreatedAt(t, s, first, 10)
	setTaskCreatedAt(t, s, second, 20)
	if _, err := s.db.ExecContext(ctx, `CREATE TABLE assignment_actor_audit(task_id TEXT,origin_json TEXT);
 CREATE TRIGGER assignment_actor_audit_insert AFTER UPDATE OF status ON tasks WHEN NEW.status='in_progress'
 BEGIN INSERT INTO assignment_actor_audit VALUES(NEW.id,(SELECT origin_json FROM task_mutation_context WHERE id=1)); END;`); err != nil {
		t.Fatal(err)
	}
	a := taskActor()
	b := assignmentOrigin("cccccccc-cccc-4ccc-8ccc-cccccccccccc", "dddddddd-dddd-4ddd-8ddd-dddddddddddd", "claude", "linux")
	reportAssignmentPresence(t, s, now, "workers", 1,
		idleAssignmentAgent("tasks", *a, now),
		idleAssignmentAgent("tasks", b, now),
	)
	if err := s.ReconcileAssignments(ctx, now); err != nil {
		t.Fatal(err)
	}
	owners := make(map[string]agent.Origin)
	for _, task := range []*Task{first, second} {
		got, err := s.Task(ctx, "tasks", task.ID)
		if err != nil || got == nil || got.Task.Status != "in_progress" || got.Task.OwnerOrigin == nil ||
			(*got.Task.OwnerOrigin != *a && *got.Task.OwnerOrigin != b) {
			t.Fatalf("task %s assigned incorrectly: %+v, %v", task.ID, got, err)
		}
		owners[task.ID] = *got.Task.OwnerOrigin
	}
	if owners[first.ID] == owners[second.ID] {
		t.Fatal("one worker received two tasks")
	}
	rows, err := s.db.QueryContext(ctx, "SELECT task_id,origin_json FROM assignment_actor_audit")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	seenAudit := map[string]bool{}
	for rows.Next() {
		var id string
		var raw string
		var origin agent.Origin
		if err := rows.Scan(&id, &raw); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(raw), &origin); err != nil {
			t.Fatal(err)
		}
		seenAudit[id] = true
		if origin != owners[id] {
			t.Fatalf("task mutation trigger observed wrong origin for %s: %+v", id, origin)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(seenAudit) != 2 {
		t.Fatalf("actor audit missed assignment: %v", seenAudit)
	}
}

func TestRejectedDirectClaimLeavesTaskForFreshAssignment(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()
	if err := s.InsertProject(ctx, Project{Ident: "tasks", Kind: "adhoc", ChannelName: "internal"}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	first := makeTask(t, s, nil)
	second := makeTask(t, s, nil)
	original := taskActor()
	slot := 1
	if _, err := s.RegisterTarget(auth.WithEnrolledMachine(ctx, original.SessionID), "tasks", TargetRegistration{
		Origin: *original, Generation: original.InstanceID, Slot: &slot,
	}, now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateConversation(ctx, "tasks", first.ID, original); err != nil {
		t.Fatal(err)
	}
	for _, status := range []string{"in_progress", "todo"} {
		if _, err := s.TransitionTask(ctx, "tasks", first.ID, status, original); err != nil {
			t.Fatalf("transition original task to %s: %v", status, err)
		}
		if _, err := s.TransitionTask(ctx, "tasks", second.ID, "in_progress", original); !errors.Is(err, ErrTaskConflict) {
			t.Fatalf("second claim while original task is %s: %v", status, err)
		}
	}
	fresh := assignmentOrigin("cccccccc-cccc-4ccc-8ccc-cccccccccccc", "dddddddd-dddd-4ddd-8ddd-dddddddddddd", "codex", "linux")
	reportAssignmentPresence(t, s, now, "workers", 1, idleAssignmentAgent("tasks", *original, now))
	if err := s.ReconcileAssignments(ctx, now); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Task(ctx, "tasks", second.ID); err != nil || got.Task.Status != "todo" || got.Task.OwnerOrigin != nil {
		t.Fatalf("used session received queued task: %+v, %v", got, err)
	}
	// Keep the released task behind the requested task in the queue.
	setTaskCreatedAt(t, s, first, 20)
	setTaskCreatedAt(t, s, second, 10)
	reportAssignmentPresence(t, s, now, "workers", 2, idleAssignmentAgent("tasks", *original, now), idleAssignmentAgent("tasks", fresh, now))
	if err := s.ReconcileAssignments(ctx, now); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Task(ctx, "tasks", second.ID); err != nil || got.Task.Status != "in_progress" || got.Task.OwnerOrigin == nil || *got.Task.OwnerOrigin != fresh {
		t.Fatalf("fresh session did not receive queued task: %+v, %v", got, err)
	}
}

func TestUnadoptedOfferLeavesTaskSessionAvailable(t *testing.T) {
	for _, tt := range []struct {
		name     string
		complete bool
	}{
		{name: "withdrawn"},
		{name: "completed before adoption", complete: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := testStore(t)
			ctx := t.Context()
			if err := s.InsertProject(ctx, Project{Ident: "tasks", Kind: "adhoc", ChannelName: "internal"}); err != nil {
				t.Fatal(err)
			}
			now := time.Now()
			session := taskActor()
			slot := 1
			if _, err := s.RegisterTarget(auth.WithEnrolledMachine(ctx, session.SessionID), "tasks", TargetRegistration{
				Origin: *session, Generation: session.InstanceID, Slot: &slot,
			}, now); err != nil {
				t.Fatal(err)
			}
			first := makeTask(t, s, nil)
			encoded, err := json.Marshal(session)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.taskMutation(ctx, session, func(tx *sql.Tx, owner *agent.Origin) error {
				_, err := reserveAssignment(ctx, tx, *first, *owner, encoded)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if tt.complete {
				completed, err := s.UpdateTaskWorkflow(ctx, "tasks", first.ID, TaskWorkflowUpdate{
					Status: "done", Changeset: json.RawMessage("null"), Policy: TaskTransitionPolicy{HumanRequest: true},
				}, nil)
				if err != nil || completed.Status != "done" || completed.OwnerOrigin == nil || *completed.OwnerOrigin != *session {
					t.Fatalf("completion did not retain the offered owner: %+v, %v", completed, err)
				}
			} else {
				if _, err := s.ApplyTaskTransition(ctx, "tasks", first.ID, "todo", nil, TaskTransitionPolicy{HumanRequest: true}); err != nil {
					t.Fatal(err)
				}
				other := assignmentOrigin("cccccccc-cccc-4ccc-8ccc-cccccccccccc", "dddddddd-dddd-4ddd-8ddd-dddddddddddd", "codex", "linux")
				if _, err := s.TransitionTask(ctx, "tasks", first.ID, "in_progress", &other); err != nil {
					t.Fatal(err)
				}
			}
			second := makeTask(t, s, nil)
			reportAssignmentPresence(t, s, now, "workers", 1, idleAssignmentAgent("tasks", *session, now))
			if err := s.ReconcileAssignments(ctx, now); err != nil {
				t.Fatal(err)
			}
			if got, err := s.Task(ctx, "tasks", second.ID); err != nil || got.Task.OwnerOrigin == nil || *got.Task.OwnerOrigin != *session {
				t.Fatalf("ended offer blocked a fresh assignment: %+v, %v", got, err)
			}
		})
	}
}

func TestAssignmentGoalMatcherIsExactForNormalAndReviewTasks(t *testing.T) {
	ctx := context.Background()
	s := taskStore(t)
	selected := "ship"
	other := "Ship"
	candidate := assignmentCandidate{
		origin:   *taskActor(),
		presence: AgentPresence{PresenceAgent: PresenceAgent{ProjectIdent: "tasks", Origin: *taskActor(), Goal: &selected}, State: "idle"},
	}
	for _, test := range []struct {
		name   string
		labels []string
		goal   *string
		want   bool
	}{
		{name: "untagged normal task remains unrestricted", want: true},
		{name: "matching normal goal", goal: &selected, want: true},
		{name: "normal goal is case sensitive", goal: &other},
		{name: "matching review goal", labels: []string{"task-review"}, goal: &selected, want: true},
		{name: "review goal mismatch", labels: []string{"task-review"}, goal: &other},
	} {
		t.Run(test.name, func(t *testing.T) {
			task, err := s.InsertTask(ctx, TaskInsert{Project: "tasks", Title: test.name, Reporter: "fixture", Labels: test.labels, Goal: test.goal}, nil)
			if err != nil {
				t.Fatal(err)
			}
			got, err := assignmentEligible(ctx, s.db, *task, candidate)
			if err != nil || got != test.want {
				t.Fatalf("eligible=%v err=%v want=%v", got, err, test.want)
			}
		})
	}
}

func TestReconcileAssignmentsFailsClosedForUnavailableSessions(t *testing.T) {
	s := taskStore(t)
	ctx := context.Background()
	now := time.UnixMilli(1_800_000_000_000)
	task, err := s.InsertTask(ctx, TaskInsert{Project: "tasks", Title: "Windows", Reporter: "fixture", Labels: []string{"os:windows"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	linux := assignmentOrigin("cccccccc-cccc-4ccc-8ccc-cccccccccccc", "dddddddd-dddd-4ddd-8ddd-dddddddddddd", "claude", "linux")
	unknown := idleAssignmentAgent("tasks", assignmentOrigin("eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee", "ffffffff-ffff-4fff-8fff-ffffffffffff", "codex", "windows"), now)
	unknown.LastActivityAt = nil
	busy := idleAssignmentAgent("tasks", assignmentOrigin("11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222", "codex", "windows"), now)
	busy.Busy = true
	draft := idleAssignmentAgent("tasks", assignmentOrigin("33333333-3333-4333-8333-333333333333", "44444444-4444-4444-8444-444444444444", "codex", "windows"), now)
	draft.Draft = true
	noOptIn := idleAssignmentAgent("tasks", assignmentOrigin("55555555-5555-4555-8555-555555555555", "66666666-6666-4666-8666-666666666666", "codex", "windows"), now)
	noOptIn.AutoAssign = false
	staleAt := now.Add(-time.Duration(presenceGoneAfter) * time.Millisecond)
	stale := idleAssignmentAgent("tasks", assignmentOrigin("77777777-7777-4777-8777-777777777777", "88888888-8888-4888-8888-888888888888", "codex", "windows"), staleAt)
	reportAssignmentPresence(t, s, staleAt, "unavailable", 1, stale)
	reportAssignmentPresence(t, s, now, "workers", 1,
		idleAssignmentAgent("tasks", linux, now), unknown, busy, draft, noOptIn,
	)
	if err := s.ReconcileAssignments(ctx, now); err != nil {
		t.Fatal(err)
	}
	got, err := s.Task(ctx, "tasks", task.ID)
	if err != nil || got.Task.Status != "todo" {
		t.Fatalf("ineligible worker claimed OS-restricted task: %+v, %v", got, err)
	}
}

func TestReconcileAssignmentsRepeatedAndConcurrentTicksDoNotDuplicate(t *testing.T) {
	s := taskStore(t)
	ctx := context.Background()
	now := time.UnixMilli(1_800_000_000_000)
	first := makeTask(t, s, nil)
	second, err := s.InsertTask(ctx, TaskInsert{Project: "tasks", Title: "Later", Reporter: "fixture"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	a := taskActor()
	reportAssignmentPresence(t, s, now, "workers", 1, idleAssignmentAgent("tasks", *a, now))
	results := make(chan error, 2)
	for range 2 {
		go func() { results <- s.ReconcileAssignments(ctx, now) }()
	}
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	for range 3 {
		if err := s.ReconcileAssignments(ctx, now); err != nil {
			t.Fatal(err)
		}
	}
	gotFirst, err := s.Task(ctx, "tasks", first.ID)
	if err != nil || gotFirst.Task.Status != "in_progress" || gotFirst.Task.OwnerOrigin == nil || *gotFirst.Task.OwnerOrigin != *a {
		t.Fatalf("first task not assigned once: %+v, %v", gotFirst, err)
	}
	gotSecond, err := s.Task(ctx, "tasks", second.ID)
	if err != nil || gotSecond.Task.Status != "todo" {
		t.Fatalf("one session received multiple tasks: %+v, %v", gotSecond, err)
	}
}

func TestReconcileAssignmentsKeepsProjectIsolation(t *testing.T) {
	s := taskStore(t)
	ctx := context.Background()
	if err := s.InsertProject(ctx, fixtureProject("other")); err != nil {
		t.Fatal(err)
	}
	first := makeTask(t, s, nil)
	other, err := s.InsertTask(ctx, TaskInsert{Project: "other", Title: "Other project", Reporter: "fixture"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.UnixMilli(1_800_000_000_000)
	a := taskActor()
	reportAssignmentPresence(t, s, now, "workers", 1, idleAssignmentAgent("tasks", *a, now))
	if err := s.ReconcileAssignments(ctx, now); err != nil {
		t.Fatal(err)
	}
	gotFirst, err := s.Task(ctx, "tasks", first.ID)
	if err != nil || gotFirst.Task.Status != "in_progress" {
		t.Fatalf("same-project task not assigned: %+v, %v", gotFirst, err)
	}
	gotOther, err := s.Task(ctx, "other", other.ID)
	if err != nil || gotOther.Task.Status != "todo" {
		t.Fatalf("cross-project task was assigned: %+v, %v", gotOther, err)
	}
}

func TestReconcileAssignmentsSuppressesExplicitReleaseUntilTaskChanges(t *testing.T) {
	s := taskStore(t)
	ctx := context.Background()
	now := time.UnixMilli(1_800_000_000_000)
	task := makeTask(t, s, nil)
	a := taskActor()
	if _, err := s.TransitionTask(ctx, "tasks", task.ID, "in_progress", a); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TransitionTask(ctx, "tasks", task.ID, "todo", a); err != nil {
		t.Fatal(err)
	}
	var releases int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM assignment_releases WHERE task_id=?", task.ID).Scan(&releases); err != nil || releases != 1 {
		t.Fatalf("release not recorded: count=%d err=%v", releases, err)
	}
	a.InstanceID = "88888888-8888-4888-8888-888888888888"
	reportAssignmentPresence(t, s, now, "workers", 1, idleAssignmentAgent("tasks", *a, now))
	for range 2 {
		if err := s.ReconcileAssignments(ctx, now); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.Task(ctx, "tasks", task.ID)
	if err != nil || got.Task.Status != "todo" {
		t.Fatalf("released task looped back to same session: %+v, %v", got, err)
	}
	if _, err := s.db.ExecContext(ctx, "UPDATE tasks SET title='Changed work' WHERE id=?", task.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.ReconcileAssignments(ctx, now); err != nil {
		t.Fatal(err)
	}
	got, err = s.Task(ctx, "tasks", task.ID)
	if err != nil || got.Task.Status != "in_progress" {
		t.Fatalf("task change did not clear release suppression: %+v, %v", got, err)
	}
}

func TestReconcileAssignmentsUsesPresenceClockAtExactBoundaries(t *testing.T) {
	s := taskStore(t)
	ctx := context.Background()
	now := time.UnixMilli(1_800_000_000_000)
	task := makeTask(t, s, nil)
	a := taskActor()
	activity := now.Add(-time.Duration(presenceIdleAfter) * time.Millisecond).UnixMilli()
	reportAssignmentPresence(t, s, now, "workers", 1, PresenceAgent{ProjectIdent: "tasks", Origin: *a, AutoAssign: true, LastActivityAt: &activity})
	if err := s.ReconcileAssignments(ctx, now); err != nil {
		t.Fatal(err)
	}
	got, err := s.Task(ctx, "tasks", task.ID)
	if err != nil || got.Task.Status != "in_progress" {
		t.Fatalf("exact idle boundary was not eligible: %+v, %v", got, err)
	}

	// A backwards caller clock must use Presence's persisted monotonic clock.
	second, err := s.InsertTask(ctx, TaskInsert{Project: "tasks", Title: "Backward clock", Reporter: "fixture"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	b := assignmentOrigin("cccccccc-cccc-4ccc-8ccc-cccccccccccc", "dddddddd-dddd-4ddd-8ddd-dddddddddddd", "claude", "linux")
	reportAssignmentPresence(t, s, now, "other-worker", 1, idleAssignmentAgent("tasks", b, now))
	if err := s.ReconcileAssignments(ctx, now.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	got, err = s.Task(ctx, "tasks", second.ID)
	if err != nil || got.Task.Status != "in_progress" {
		t.Fatalf("backwards clock lost eligible assignment: %+v, %v", got, err)
	}
}

func TestAssignmentBatchFailureRollsBackClaimsAndEvents(t *testing.T) {
	s := taskStore(t)
	ctx := context.Background()
	a := makeTask(t, s, nil)
	b := makeTask(t, s, nil)
	setTaskCreatedAt(t, s, a, 1)
	setTaskCreatedAt(t, s, b, 2)
	if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER fail_assignment BEFORE UPDATE ON tasks
 WHEN NEW.status='in_progress' AND OLD.created_at=2
 BEGIN SELECT RAISE(ABORT,'injected assignment failure'); END;`); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	other := *taskActor()
	other.SessionID = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	other.InstanceID = "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
	reportAssignmentPresence(t, s, now, "host", 1,
		idleAssignmentAgent("tasks", *taskActor(), now), idleAssignmentAgent("tasks", other, now))
	before, err := s.TaskEvents(ctx, EventQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ReconcileAssignments(ctx, now); err == nil {
		t.Fatal("injected failure was swallowed")
	}
	for _, task := range []*Task{a, b} {
		got, err := s.Task(ctx, "tasks", task.ID)
		if err != nil || got.Task.Status != "todo" || got.Task.OwnerOrigin != nil {
			t.Fatalf("failed tick left partial claim: %+v, %v", got, err)
		}
	}
	after, err := s.TaskEvents(ctx, EventQuery{})
	if err != nil || len(after) != len(before) {
		t.Fatalf("failed tick published durable events: before=%d after=%d err=%v", len(before), len(after), err)
	}
	var turns int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM assignment_turns WHERE project='tasks'").Scan(&turns); err != nil || turns != 0 {
		t.Fatalf("failed tick changed ordinary/review turn: count=%d err=%v", turns, err)
	}
	var actor *string
	if err := s.db.QueryRowContext(ctx, "SELECT origin_json FROM task_mutation_context WHERE id=1").Scan(&actor); err != nil || actor != nil {
		t.Fatalf("mutation context leaked: %v %v", actor, err)
	}
	if _, err := s.db.ExecContext(ctx, "DROP TRIGGER fail_assignment"); err != nil {
		t.Fatal(err)
	}
	if err := s.ReconcileAssignments(ctx, now); err != nil {
		t.Fatal(err)
	}
	for _, task := range []*Task{a, b} {
		got, err := s.Task(ctx, "tasks", task.ID)
		if err != nil || got.Task.Status != "in_progress" {
			t.Fatalf("retry failed: %+v, %v", got, err)
		}
	}
}

func TestReconcileAssignmentsRanksMachinesAndEnforcesTaskAgentLimits(t *testing.T) {
	// machineAgent is one live session of a machine in a pass. Sessions 1-9
	// run on alpha, 11-19 on beta, 21-29 on gamma and 31-39 on delta.
	type machineAgent struct {
		session  int
		busy     bool
		chat     bool
		released bool
	}
	hostOf := func(session int) string {
		return []string{"alpha", "beta", "gamma", "delta"}[session/10]
	}
	tests := []struct {
		name     string
		settings []MachineSetting
		passes   [][]machineAgent
		// want is the number of tasks each machine owns after every pass.
		want []map[string]int
	}{
		{
			name:     "limit reached on the preferred machine spills to the next",
			settings: []MachineSetting{{"alpha", 2}, {"beta", 50}},
			passes: [][]machineAgent{
				{{session: 1}, {session: 11}},
				{{session: 1, busy: true}, {session: 2}, {session: 11}},
				{{session: 1, busy: true}, {session: 2, busy: true}, {session: 3}, {session: 11, busy: true}, {session: 12}},
			},
			want: []map[string]int{{"alpha": 1}, {"alpha": 2, "beta": 1}, {"alpha": 2, "beta": 2}},
		},
		{
			name:     "lower rank waits while the preferred machine has capacity and no idle session",
			settings: []MachineSetting{{"alpha", 5}, {"beta", 50}},
			passes: [][]machineAgent{
				{{session: 1}, {session: 11}},
				{{session: 1, busy: true}, {session: 11}},
				{{session: 1, busy: true}, {session: 2}, {session: 11}},
			},
			want: []map[string]int{{"alpha": 1}, {"alpha": 1}, {"alpha": 2}},
		},
		{
			name:     "hostname comparison ignores case",
			settings: []MachineSetting{{"ALPHA", 1}, {"Beta", 50}},
			passes:   [][]machineAgent{{{session: 1}, {session: 11}}},
			want:     []map[string]int{{"alpha": 1, "beta": 1}},
		},
		{
			name:     "unlisted machines share the last rank",
			settings: []MachineSetting{{"alpha", 50}},
			passes:   [][]machineAgent{{{session: 21}, {session: 31}}},
			want:     []map[string]int{{"gamma": 1, "delta": 1}},
		},
		{
			name:     "unlisted machine waits for a listed machine",
			settings: []MachineSetting{{"beta", 50}},
			passes:   [][]machineAgent{{{session: 11}, {session: 21}}},
			want:     []map[string]int{{"beta": 1}},
		},
		{
			name:     "no saved list keeps one task for every idle machine",
			settings: nil,
			passes:   [][]machineAgent{{{session: 1}, {session: 11}}},
			want:     []map[string]int{{"alpha": 1, "beta": 1}},
		},
		{
			name:     "chat session on the preferred machine is ignored",
			settings: []MachineSetting{{"alpha", 50}, {"beta", 50}},
			passes:   [][]machineAgent{{{session: 1, chat: true}, {session: 11}}},
			want:     []map[string]int{{"beta": 1}},
		},
		{
			name:     "session that released the tasks does not hold them back",
			settings: []MachineSetting{{"alpha", 50}, {"beta", 50}},
			passes:   [][]machineAgent{{{session: 1, released: true}, {session: 11}}},
			want:     []map[string]int{{"beta": 1}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := taskStore(t)
			ctx := context.Background()
			now := time.UnixMilli(1_800_000_000_000)
			if _, err := s.SetMachineSettings(ctx, tt.settings); err != nil {
				t.Fatal(err)
			}
			tasks := make([]*Task, 5)
			for i := range tasks {
				tasks[i] = makeTask(t, s, nil)
				setTaskCreatedAt(t, s, tasks[i], int64(10*(i+1)))
			}
			for pass, agents := range tt.passes {
				reports := make(map[string][]PresenceAgent)
				for _, entry := range agents {
					origin := machineSession(entry.session)
					host := hostOf(entry.session)
					presence := idleAssignmentAgent("tasks", origin, now)
					presence.Hostname, presence.Busy = &host, entry.busy
					reports[host] = append(reports[host], presence)
					if pass > 0 {
						continue
					}
					if entry.chat {
						markChatSession(t, s, "tasks", origin)
					}
					for _, task := range tasks {
						if !entry.released {
							break
						}
						if _, err := s.db.ExecContext(ctx, "INSERT INTO assignment_releases(task_id,session_id,instance_id) VALUES(?,?,?)", task.ID, origin.SessionID, origin.InstanceID); err != nil {
							t.Fatal(err)
						}
					}
				}
				for host, presence := range reports {
					reportAssignmentPresence(t, s, now, host, int64(pass+1), presence...)
				}
				if err := s.ReconcileAssignments(ctx, now); err != nil {
					t.Fatal(err)
				}
				got := make(map[string]int)
				for _, task := range tasks {
					detail, err := s.Task(ctx, "tasks", task.ID)
					if err != nil {
						t.Fatal(err)
					}
					if owner := detail.Task.OwnerOrigin; owner != nil {
						var session int
						if _, err := fmt.Sscanf(owner.SessionID[:8], "%d", &session); err != nil {
							t.Fatal(err)
						}
						got[hostOf(session)]++
					}
				}
				if !reflect.DeepEqual(got, tt.want[pass]) {
					t.Fatalf("tasks owned per machine after pass %d\n Recv: %#v\n Want %#v", pass+1, got, tt.want[pass])
				}
			}
		})
	}
}

func TestReconcileAssignmentsLeavesQueuedTaskWaitingOnAnAnswer(t *testing.T) {
	tests := []struct {
		name       string
		answered   bool
		wantStatus string
	}{
		{name: "unanswered question keeps the task queued", wantStatus: "todo"},
		{name: "answered question lets the task start", answered: true, wantStatus: "in_progress"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := taskStore(t)
			ctx := context.Background()
			now := time.UnixMilli(1_800_000_000_000)
			task := makeTask(t, s, nil)
			a := taskActor()
			reportAssignmentPresence(t, s, now, "workers", 1, idleAssignmentAgent("tasks", *a, now))
			if err := s.ReconcileAssignments(ctx, now); err != nil {
				t.Fatal(err)
			}
			question, err := s.AskTaskQuestion(ctx, "tasks", task.ID, "Which branch?", nil, a)
			if err != nil {
				t.Fatal(err)
			}
			// The task returns to the queue while it is still reserved for its owner.
			if _, err := s.db.ExecContext(ctx, "UPDATE tasks SET status='todo',started_at=NULL WHERE id=?", task.ID); err != nil {
				t.Fatal(err)
			}
			if tt.answered {
				if _, err := s.AnswerTaskQuestion(ctx, "tasks", task.ID, question.ID, "main"); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.ReconcileAssignments(ctx, now); err != nil {
				t.Fatal(err)
			}
			got, err := s.Task(ctx, "tasks", task.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.Task.Status != tt.wantStatus {
				t.Errorf("status after reconcile\n Recv: %#v\n Want %#v", got.Task.Status, tt.wantStatus)
			}
		})
	}
}

func TestReconcileAssignmentsKeepsEveryRouteOnTheScheduledMachine(t *testing.T) {
	origin := assignmentOrigin("cccccccc-cccc-4ccc-8ccc-cccccccccccc", "dddddddd-dddd-4ddd-8ddd-dddddddddddd", "codex", "linux")
	session, _ := json.Marshal(sessionTaskRouting{Mode: "session", Hostname: "Defcon1", Target: &RegisteredTargetIdentity{Origin: origin, Generation: origin.InstanceID}})
	tests := []struct {
		name     string
		routing  string
		hostname string
		assigned bool
	}{
		{name: "automatic route on another machine", routing: `{"mode":"auto","hostname":"Defcon1"}`, hostname: "Defcon2", assigned: false},
		{name: "automatic route on the scheduled machine", routing: `{"mode":"auto","hostname":"Defcon1"}`, hostname: "DEFCON1", assigned: true},
		{name: "session reservation whose machine changed its hostname", routing: string(session), hostname: "Defcon2", assigned: false},
		{name: "session reservation on the scheduled machine", routing: string(session), hostname: "defcon1", assigned: true},
		{name: "machine route whose machine changed its hostname", routing: `{"mode":"machine","target":{"machine_id":"m","provider":"codex"},"hostname":"Defcon1"}`, hostname: "Defcon2", assigned: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := taskStore(t)
			ctx := context.Background()
			now := time.UnixMilli(1_800_000_000_000)
			task := makeTask(t, s, nil)
			if _, err := s.db.ExecContext(ctx, "UPDATE tasks SET routing_json=? WHERE id=?", tt.routing, task.ID); err != nil {
				t.Fatal(err)
			}
			worker := idleAssignmentAgent("tasks", origin, now)
			worker.Hostname = &tt.hostname
			reportAssignmentPresence(t, s, now, "workers", 1, worker)
			if err := s.ReconcileAssignments(ctx, now); err != nil {
				t.Fatal(err)
			}
			got, err := s.Task(ctx, "tasks", task.ID)
			if err != nil || (got.Task.OwnerOrigin != nil) != tt.assigned {
				t.Errorf("assignment of %s on %s\n Recv: owner %+v, %v\n Want assigned=%v", tt.routing, tt.hostname, got.Task.OwnerOrigin, err, tt.assigned)
			}
		})
	}
}
