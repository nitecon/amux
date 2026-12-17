package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/controllers"
	"github.com/nitecon/amux/fism"
	"github.com/nitecon/amux/worker/identity/agent"
)

func assignmentClock(at int64) fism.Event {
	return fism.Event{UID: uuid.NewString(), ID: "clock.tick", Version: 1, EmittedAt: at}
}

func TestReconcileRouterAssignmentsDoesNotReconcilePresence(t *testing.T) {
	ctx := context.Background()
	s := taskStore(t)
	now := time.UnixMilli(1_800_500_000_000)
	task := makeTask(t, s, nil)
	agent := idleAssignmentAgent("tasks", assignmentOrigin("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", "codex", "linux"), now)
	// A recent activity is still busy in stored state. The clock event must not
	// derive idle state as ReconcileRouterPresence would.
	activity := now.UnixMilli()
	agent.LastActivityAt = &activity
	reportAssignmentPresence(t, s, now, "router-workers", 1, agent)
	var before int64
	if err := s.db.QueryRowContext(ctx, "SELECT observed_at FROM amux_presence_clock WHERE id=1").Scan(&before); err != nil {
		t.Fatal(err)
	}
	event := assignmentClock(now.Add(time.Minute).UnixMilli())
	if err := s.ReconcileRouterAssignments(ctx, event); err != nil {
		t.Fatal(err)
	}
	var after int64
	if err := s.db.QueryRowContext(ctx, "SELECT observed_at FROM amux_presence_clock WHERE id=1").Scan(&after); err != nil || after != before {
		t.Fatalf("assignment advanced presence clock: before=%d after=%d err=%v", before, after, err)
	}
	got, err := s.Task(ctx, "tasks", task.ID)
	if err != nil || got.Task.Status != "todo" {
		t.Fatalf("assignment derived idle from clock event: task=%+v err=%v", got, err)
	}
	items, err := s.Presence(ctx, "tasks")
	if err != nil || len(items) != 1 || items[0].State != "busy" {
		t.Fatalf("presence state changed: items=%+v err=%v", items, err)
	}
}

func TestReconcileRouterAssignmentsDisabledAndGuards(t *testing.T) {
	ctx := context.Background()
	s := taskStore(t)
	now := time.UnixMilli(1_800_510_000_000)
	task := makeTask(t, s, nil)
	idle := idleAssignmentAgent("tasks", assignmentOrigin("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", "codex", "linux"), now)
	busy := idleAssignmentAgent("tasks", assignmentOrigin("cccccccc-cccc-4ccc-8ccc-cccccccccccc", "dddddddd-dddd-4ddd-8ddd-dddddddddddd", "codex", "linux"), now)
	busy.Busy = true
	staleAt := now.Add(-time.Duration(presenceGoneAfter) * time.Millisecond)
	stale := idleAssignmentAgent("tasks", assignmentOrigin("eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee", "ffffffff-ffff-4fff-8fff-ffffffffffff", "codex", "linux"), staleAt)
	reportAssignmentPresence(t, s, now, "router-workers", 1, idle, busy)
	reportAssignmentPresence(t, s, staleAt, "stale-worker", 1, stale)
	if _, err := s.db.ExecContext(ctx, "INSERT INTO settings(key,value) VALUES('plugin.assignment.enabled','false')"); err != nil {
		t.Fatal(err)
	}
	if err := s.ReconcileRouterAssignments(ctx, assignmentClock(now.UnixMilli())); err != nil {
		t.Fatal(err)
	}
	got, err := s.Task(ctx, "tasks", task.ID)
	if err != nil || got.Task.Status != "todo" {
		t.Fatalf("disabled assignment claimed task: task=%+v err=%v", got, err)
	}
	if _, err := s.db.ExecContext(ctx, "DELETE FROM settings WHERE key='plugin.assignment.enabled'"); err != nil {
		t.Fatal(err)
	}
	if err := s.ReconcileRouterAssignments(ctx, assignmentClock(now.UnixMilli())); err != nil {
		t.Fatal(err)
	}
	got, err = s.Task(ctx, "tasks", task.ID)
	if err != nil || got.Task.Status != "in_progress" || got.Task.OwnerOrigin == nil || got.Task.OwnerOrigin.SessionID != idle.Origin.SessionID {
		t.Fatalf("busy or expired session won allocation: task=%+v err=%v", got, err)
	}
}

func TestPluginEnabledWhitelistAndDefaults(t *testing.T) {
	ctx := context.Background()
	s := presenceStore(t, filepath.Join(t.TempDir(), "router-assignment-plugins.db"))
	for _, id := range []string{"assignment", "notifier", "reminder", "review", "reclaim"} {
		enabled, err := s.PluginEnabled(ctx, id)
		if err != nil || !enabled {
			t.Fatalf("plugin %q default enabled=%v err=%v", id, enabled, err)
		}
	}
	if _, err := s.PluginEnabled(ctx, "unknown"); err == nil {
		t.Fatal("unknown plugin ID accepted")
	}
	if _, err := s.db.ExecContext(ctx, "INSERT INTO settings(key,value) VALUES('plugin.review.enabled','0')"); err != nil {
		t.Fatal(err)
	}
	if enabled, err := s.PluginEnabled(ctx, "review"); err != nil || !enabled {
		t.Fatalf("only literal false should disable: enabled=%v err=%v", enabled, err)
	}
	if _, err := s.db.ExecContext(ctx, "UPDATE settings SET value='false' WHERE key='plugin.review.enabled'"); err != nil {
		t.Fatal(err)
	}
	if enabled, err := s.PluginEnabled(ctx, "review"); err != nil || enabled {
		t.Fatalf("literal false did not disable: enabled=%v err=%v", enabled, err)
	}
}

func TestLivePresenceSnapshotUsesMaxClockAndNow(t *testing.T) {
	ctx := context.Background()
	s := presenceStore(t, filepath.Join(t.TempDir(), "router-assignment-snapshot.db"))
	now := time.UnixMilli(1_800_520_000_000)
	agent := presenceAgent("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb")
	agent.LastActivityAt = int64Pointer(now.UnixMilli())
	reportAssignmentPresence(t, s, now, "snapshot-worker", 1, agent)
	if _, err := s.db.ExecContext(ctx, "UPDATE amux_presence_clock SET observed_at=? WHERE id=1", now.Add(time.Minute).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	items, observed, err := livePresenceSnapshot(ctx, s.db, now.UnixMilli())
	if err != nil || observed != now.Add(time.Minute).UnixMilli() || len(items) != 1 {
		t.Fatalf("snapshot did not use stored clock: observed=%d items=%+v err=%v", observed, items, err)
	}
	items, observed, err = livePresenceSnapshot(ctx, s.db, now.Add(2*time.Minute).UnixMilli())
	if err != nil || observed != now.Add(2*time.Minute).UnixMilli() || len(items) != 0 {
		t.Fatalf("snapshot did not use newer supplied time for TTL: observed=%d items=%+v err=%v", observed, items, err)
	}
	items, observed, err = livePresenceSnapshot(ctx, s.db, now.Add(-time.Minute).UnixMilli())
	if err != nil || observed != now.Add(time.Minute).UnixMilli() || len(items) != 1 {
		t.Fatalf("out-of-order snapshot regressed clock or resurrected state: observed=%d items=%+v err=%v", observed, items, err)
	}
	_, observed, err = livePresenceSnapshot(ctx, s.db, now.Add(3*time.Minute).UnixMilli())
	if err != nil || observed != now.Add(3*time.Minute).UnixMilli() {
		t.Fatalf("empty snapshot observed=%d err=%v", observed, err)
	}
}

func TestReconcileRouterAssignmentsReplayAndConcurrentClock(t *testing.T) {
	ctx := context.Background()
	s := taskStore(t)
	now := time.UnixMilli(1_800_530_000_000)
	task := makeTask(t, s, nil)
	agent := idleAssignmentAgent("tasks", assignmentOrigin("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", "codex", "linux"), now)
	reportAssignmentPresence(t, s, now, "router-workers", 1, agent)
	event := assignmentClock(now.UnixMilli())
	var group sync.WaitGroup
	errCh := make(chan error, 2)
	for range 2 {
		group.Add(1)
		go func() { defer group.Done(); errCh <- s.ReconcileRouterAssignments(ctx, event) }()
	}
	group.Wait()
	close(errCh)
	for err := range errCh {
		if err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := s.ReconcileRouterAssignments(ctx, event); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.Task(ctx, "tasks", task.ID)
	if err != nil || got.Task.Status != "in_progress" || got.Task.OwnerOrigin == nil || got.Task.OwnerOrigin.SessionID != agent.Origin.SessionID {
		t.Fatalf("idempotent event produced invalid claim: task=%+v err=%v", got, err)
	}
	var taskStatus string
	if err := s.db.QueryRowContext(ctx, "SELECT status FROM tasks WHERE id=?", task.ID).Scan(&taskStatus); err != nil || taskStatus != "in_progress" {
		t.Fatalf("replayed clock changed the claimed task: status=%q err=%v", taskStatus, err)
	}
}

func int64Pointer(value int64) *int64 { return &value }

func TestAssignmentReconcileReleasesIneligibleTodoReviewOwner(t *testing.T) {
	for _, addExclusion := range []bool{false, true} {
		name := "peer comes online after fallback offer"
		if addExclusion {
			name = "exclusion added after offer"
		}
		t.Run(name, func(t *testing.T) {
			s := taskStore(t)
			ctx := context.Background()
			now := time.Now()
			owner := reviewAssignmentAgent("tasks", "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", "codex", "linux", now, true, false)
			peer := reviewAssignmentAgent("tasks", "cccccccc-cccc-4ccc-8ccc-cccccccccccc", "dddddddd-dddd-4ddd-8ddd-dddddddddddd", "claude", "linux", now, true, true)
			labels := []string{"task-review"}
			if !addExclusion {
				labels = append(labels, "review-exclude:"+owner.Origin.SessionID)
			}
			task := reviewTask(t, s, labels)
			reportAssignmentPresence(t, s, now, "workers", 1, owner)
			if err := s.ReconcilePresence(ctx, now); err != nil {
				t.Fatal(err)
			}
			definitions := append(nativePresenceDefinitions(), controllers.NotificationEventDefinitions()...)
			runtime, err := fism.NewRuntime(s, s.EventBus(), definitions, []fism.Controller{assignmentNotifyObserver()}, fism.RunConfig{})
			if err != nil {
				t.Fatal(err)
			}
			event := fism.Event{ID: "clock.tick", Version: 1, UID: "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee", EmittedAt: now.UnixMilli()}
			reconcile := func() {
				t.Helper()
				if err := s.ReconcileRouterAssignmentsWithRegistry(ctx, runtime.Registry(), event); err != nil {
					t.Fatal(err)
				}
			}
			reconcile()
			reconcile() // A valid sole-session fallback must survive later ticks.
			got, err := s.Task(ctx, "tasks", task.ID)
			if err != nil || got.Task.Status != "todo" || got.Task.OwnerOrigin == nil || *got.Task.OwnerOrigin != owner.Origin {
				t.Fatalf("initial offer = %+v, %v", got, err)
			}
			assertEqual(t, s.db, "SELECT COUNT(*) FROM assignment_offers", int64(1))
			if addExclusion {
				labels = append(labels, "review-exclude:"+owner.Origin.SessionID)
				encoded, err := json.Marshal(labels)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := s.db.ExecContext(ctx, "UPDATE tasks SET labels=? WHERE id=?", string(encoded), task.ID); err != nil {
					t.Fatal(err)
				}
			}
			reportAssignmentPresence(t, s, now, "workers", 2, owner, peer)
			if err := s.ReconcilePresence(ctx, now); err != nil {
				t.Fatal(err)
			}
			reconcile()
			got, err = s.Task(ctx, "tasks", task.ID)
			if err != nil || got.Task.Status != "todo" || got.Task.OwnerOrigin != nil || got.Task.OwnerAgentID != nil {
				t.Fatalf("excluded review owner was not released: %+v, %v", got, err)
			}
			assertEqual(t, s.db, "SELECT COUNT(*) FROM assignment_offers", int64(0))
			peer.Busy = false
			reportAssignmentPresence(t, s, now, "workers", 3, owner, peer)
			if err := s.ReconcilePresence(ctx, now); err != nil {
				t.Fatal(err)
			}
			reconcile()
			got, err = s.Task(ctx, "tasks", task.ID)
			if err != nil || got.Task.OwnerOrigin == nil || *got.Task.OwnerOrigin != peer.Origin {
				t.Fatalf("released review was not offered to eligible peer: %+v, %v", got, err)
			}
			if _, err := s.TransitionTask(ctx, "tasks", task.ID, "in_progress", &peer.Origin); err != nil {
				t.Fatal(err)
			}
			encoded, err := json.Marshal(append(labels, "review-exclude:"+peer.Origin.SessionID))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.ExecContext(ctx, "UPDATE tasks SET labels=? WHERE id=?", string(encoded), task.ID); err != nil {
				t.Fatal(err)
			}
			reconcile()
			got, err = s.Task(ctx, "tasks", task.ID)
			if err != nil || got.Task.Status != "in_progress" || got.Task.OwnerOrigin == nil || *got.Task.OwnerOrigin != peer.Origin {
				t.Fatalf("started review lost its owner: %+v, %v", got, err)
			}
		})
	}
}

func assignmentNotifyObserver() fism.Controller {
	return fism.Controller{
		Definition: fism.ControllerDefinition{ID: "assignment-notify-observer", Subscriptions: []fism.Subscription{{Event: controllers.NotifyEventID, MinVersion: 1, MaxVersion: 1}}},
		Exec: []fism.Step{func(context.Context, fism.Event, *fism.StepContext) fism.Outcome {
			return fism.Outcome{Kind: fism.Continue}
		}},
	}
}

type gatedAssignmentPresence struct {
	*Store
	entered, released chan struct{}
}

func (p *gatedAssignmentPresence) ReconcileRouterPresence(ctx context.Context, r *fism.Registry, event fism.Event) error {
	close(p.entered)
	select {
	case <-p.released:
	case <-ctx.Done():
		return ctx.Err()
	}
	return p.Store.ReconcileRouterPresence(ctx, r, event)
}

func assignmentPluginFixture(t *testing.T) (*Store, PresenceAgent, *Task, *Task) {
	t.Helper()
	s := presenceStore(t, filepath.Join(t.TempDir(), "assignment-plugin.db"))
	ctx := context.Background()
	old := time.Now().UTC().Add(-31 * time.Second)
	activity := old.UnixMilli()
	agent := presenceAgent("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb")
	agent.AutoAssign = true
	agent.ReviewContextClear = true
	agent.LastActivityAt = &activity
	if ok, err := s.ReportPresence(ctx, PresenceReport{Source: "worker:assignment", Sequence: 1, Agents: []PresenceAgent{agent}}, old); err != nil || !ok {
		t.Fatalf("report %v %v", ok, err)
	}
	first, err := s.InsertTask(ctx, TaskInsert{Project: "presence", Title: "Oldest work", Reporter: "fixture"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.InsertTask(ctx, TaskInsert{Project: "presence", Title: "Later work", Reporter: "fixture"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	setTaskCreatedAt(t, s, first, 1)
	setTaskCreatedAt(t, s, second, 2)
	return s, agent, first, second
}

func TestAssignmentPluginWaitsForPresenceThenPreservesFIFOAndNativeAdoption(t *testing.T) {
	s, agent, first, second := assignmentPluginFixture(t)
	ctx := context.Background()
	gate := &gatedAssignmentPresence{Store: s, entered: make(chan struct{}), released: make(chan struct{})}
	definitions := append(append(nativePresenceDefinitions(), RouterTaskEventDefinitions()...), controllers.NotificationEventDefinitions()...)
	runtime, err := fism.NewRuntime(s, s.EventBus(), definitions, []fism.Controller{controllers.PresenceController(gate), controllers.AssignmentController(s), assignmentNotifyObserver()}, fism.RunConfig{Capacity: 4})
	if err != nil {
		t.Fatal(err)
	}
	clock, err := s.EmitRouterEvent(ctx, runtime.Registry(), fism.EmitRequest{ID: "clock.tick", Version: 1, Source: "clock", Payload: []byte(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	stop := runRouterFixture(t, runtime)
	awaitRouterSignal(t, gate.entered)
	pending, err := s.RouterDeliveries(ctx, clock.Event.Seq)
	if err != nil {
		t.Fatal(err)
	}
	for _, delivery := range pending {
		if delivery.Plugin == "assignment" && delivery.State != "pending" {
			t.Fatalf("assignment bypassed presence: %+v", pending)
		}
	}
	before, err := readTask(ctx, s.db, "presence", first.ID)
	if err != nil || before.OwnerOrigin != nil {
		t.Fatalf("assignment ran before presence: %+v %v", before, err)
	}
	close(gate.released)
	waitRouterDeliveryState(t, s, clock.Event.Seq, "assignment", "completed")
	assigned, err := readTask(ctx, s.db, "presence", first.ID)
	if err != nil || assigned.Status != "todo" || assigned.StartedAt != nil || assigned.OwnerOrigin == nil || *assigned.OwnerOrigin != agent.Origin {
		t.Fatalf("oldest native assignment %+v %v", assigned, err)
	}
	later, err := readTask(ctx, s.db, "presence", second.ID)
	if err != nil || later.Status != "todo" || later.OwnerOrigin != nil {
		t.Fatalf("one session received multiple tasks %+v %v", later, err)
	}
	stop()
	if err := s.ReconcileRouterAssignments(ctx, clock.Event); err != nil {
		t.Fatal(err)
	}
	run, err := s.AdoptWorkerAssignment(ctx, "presence", &agent.Origin)
	if err != nil || run == nil || run.Task.Status != "in_progress" || run.Task.StartedAt == nil {
		t.Fatalf("worker adoption did not start reserved task: %+v %v", run, err)
	}
	again, err := s.AdoptWorkerAssignment(ctx, "presence", &agent.Origin)
	if err != nil || run.RunID != again.RunID || run.Conversation.ID != again.Conversation.ID {
		t.Fatalf("native adoption duplicated run: %+v %+v %v", run, again, err)
	}
	assertEqual(t, s.db, "SELECT COUNT(*) FROM amux_threads", int64(1))
	assertEqual(t, s.db, "SELECT COUNT(*) FROM amux_thread_commands WHERE kind='prompt'", int64(1))
	later, err = readTask(ctx, s.db, "presence", second.ID)
	if err != nil || later.OwnerOrigin != nil {
		t.Fatalf("replay allocated second task %+v %v", later, err)
	}
}

func TestAssignmentPluginDisabledStopsAndNewTickHonorsEnable(t *testing.T) {
	s, agent, first, _ := assignmentPluginFixture(t)
	ctx := context.Background()
	if _, err := s.db.Exec(`INSERT INTO settings(key,value) VALUES('plugin.assignment.enabled','false')`); err != nil {
		t.Fatal(err)
	}
	definitions := append(append(nativePresenceDefinitions(), RouterTaskEventDefinitions()...), controllers.NotificationEventDefinitions()...)
	runtime, err := fism.NewRuntime(s, s.EventBus(), definitions, []fism.Controller{controllers.PresenceController(s), controllers.AssignmentController(s), assignmentNotifyObserver()}, fism.RunConfig{Capacity: 4})
	if err != nil {
		t.Fatal(err)
	}
	disabled, err := s.EmitRouterEvent(ctx, runtime.Registry(), fism.EmitRequest{ID: "clock.tick", Version: 1, Source: "clock", Payload: []byte(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	stop := runRouterFixture(t, runtime)
	waitRouterDeliveryState(t, s, disabled.Event.Seq, "assignment", "stopped")
	current, err := readTask(ctx, s.db, "presence", first.ID)
	if err != nil || current.OwnerOrigin != nil {
		t.Fatalf("disabled plugin assigned %+v %v", current, err)
	}
	if onlyPresence(t, s).State != "idle" {
		t.Fatal("disabling assignment also stopped presence")
	}
	if _, err := s.db.Exec(`UPDATE settings SET value='true' WHERE key='plugin.assignment.enabled'`); err != nil {
		t.Fatal(err)
	}
	enabled, err := s.EmitRouterEvent(ctx, runtime.Registry(), fism.EmitRequest{ID: "clock.tick", Version: 1, Source: "clock", Payload: []byte(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	waitRouterDeliveryState(t, s, enabled.Event.Seq, "assignment", "completed")
	stop()
	current, err = readTask(ctx, s.db, "presence", first.ID)
	if err != nil || current.OwnerOrigin == nil || *current.OwnerOrigin != agent.Origin {
		t.Fatalf("enabled plugin failed to allocate %+v %v", current, err)
	}
}

func TestAssignmentPluginReservesFromTaskEventBeforeTick(t *testing.T) {
	s, agent, first, second := assignmentPluginFixture(t)
	ctx := context.Background()
	if err := s.ReconcilePresence(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	definitions := append(append(nativePresenceDefinitions(), RouterTaskEventDefinitions()...), controllers.NotificationEventDefinitions()...)
	runtime, err := fism.NewRuntime(s, s.EventBus(), definitions, []fism.Controller{
		controllers.PresenceController(s), controllers.AssignmentController(s), assignmentNotifyObserver(),
	}, fism.RunConfig{})
	if err != nil {
		t.Fatal(err)
	}
	stop := runRouterFixture(t, runtime)
	defer stop()
	if _, err := s.DrainRouterTaskOutbox(ctx, runtime.Registry(), 100); err != nil {
		t.Fatal(err)
	}
	created := awaitSourceEvent(t, s, "task.created")
	waitRouterDeliveryState(t, s, created.Seq, "assignment", "completed")
	got, err := s.Task(ctx, first.ProjectIdent, first.ID)
	if err != nil || got.Task.Status != "todo" || got.Task.OwnerOrigin == nil || *got.Task.OwnerOrigin != agent.Origin {
		t.Fatalf("task event did not reserve oldest eligible work: %+v %v", got, err)
	}
	if err := s.ReconcileRouterAssignmentsWithRegistry(ctx, runtime.Registry(), created); err != nil {
		t.Fatal(err)
	}
	got, err = s.Task(ctx, second.ProjectIdent, second.ID)
	if err != nil || got.Task.OwnerOrigin != nil {
		t.Fatalf("repeated task event double-assigned the worker: %+v %v", got, err)
	}
	assertEqual(t, s.db, "SELECT COUNT(*) FROM assignment_offers", int64(1))
}

func TestAssignmentPluginSurfacesRequestedCorrections(t *testing.T) {
	for _, scenario := range []string{"ordinary", "changes_requested"} {
		t.Run(scenario, func(t *testing.T) {
			rework := scenario == "changes_requested"
			s, implementer, source, _ := assignmentPluginFixture(t)
			ctx := context.Background()
			var reviewID string
			const corrections = "Preserve the caller identity when recording the write."
			if rework {
				if _, err := s.TransitionTask(ctx, "presence", source.ID, "in_progress", &implementer.Origin); err != nil {
					t.Fatal(err)
				}
				parked, err := s.UpdateTaskWorkflow(ctx, "presence", source.ID, TaskWorkflowUpdate{
					Status: "user_review", ReviewAction: ptr("Review the submission"), Changeset: json.RawMessage(`["main.go"]`),
				}, &implementer.Origin)
				if err != nil {
					t.Fatal(err)
				}
				if err := s.taskMutation(ctx, nil, func(tx *sql.Tx, _ *agent.Origin) error {
					reviews, err := enqueueReviewStages(ctx, tx, parked, 1, []string{"submission"})
					if err == nil {
						reviewID = reviews[0].ID
					}
					return err
				}); err != nil {
					t.Fatal(err)
				}
				reviewer := implementer.Origin
				reviewer.SessionID = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
				reviewer.Provider = "claude"
				if _, err := s.TransitionTask(ctx, "presence", reviewID, "in_progress", &reviewer); err != nil {
					t.Fatal(err)
				}
				if _, err := s.FinishSubmissionReview(ctx, "presence", reviewID, "changes_requested", corrections, nil, &reviewer); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.ReconcilePresence(ctx, time.Now()); err != nil {
				t.Fatal(err)
			}
			definitions := append(append(nativePresenceDefinitions(), RouterTaskEventDefinitions()...), controllers.NotificationEventDefinitions()...)
			runtime, err := fism.NewRuntime(s, s.EventBus(), definitions, []fism.Controller{
				controllers.PresenceController(s), controllers.AssignmentController(s), assignmentNotifyObserver(),
			}, fism.RunConfig{})
			if err != nil {
				t.Fatal(err)
			}
			if err := s.ReconcileRouterAssignmentsWithRegistry(ctx, runtime.Registry(), assignmentClock(time.Now().UnixMilli())); err != nil {
				t.Fatal(err)
			}
			got, err := s.Task(ctx, "presence", source.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.Task.OwnerOrigin == nil || *got.Task.OwnerOrigin != implementer.Origin {
				t.Fatalf("assignment did not return to implementer: %+v", got.Task)
			}
			comment := got.Comments[len(got.Comments)-1].Content
			if rework {
				if !strings.Contains(comment, "changes_requested") || !strings.Contains(comment, reviewID) || !strings.Contains(comment, "required corrections") {
					t.Fatalf("assignment lost review context: %s", comment)
				}
				if got.Comments[len(got.Comments)-2].Content != corrections {
					t.Fatal("referenced corrections are missing from source comments")
				}
			} else if !strings.Contains(comment, "Evaluate whether this task is still required") || strings.Contains(comment, "changes_requested") {
				t.Fatalf("ordinary assignment changed: %s", comment)
			}
		})
	}
}
