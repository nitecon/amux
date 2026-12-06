package worker

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/conversation"
	"github.com/nitecon/amux/providers"
	"github.com/nitecon/amux/storage"
)

func TestFailedFollowUpDoesNotStarveAssignments(t *testing.T) {
	for _, streamed := range []bool{false, true} {
		name := "polling"
		if streamed {
			name = "streamed"
		}
		t.Run(name, func(t *testing.T) { testFailedFollowUpDoesNotStarveAssignments(t, streamed) })
	}
}

func testFailedFollowUpDoesNotStarveAssignments(t *testing.T, streamed bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	remote, local, client, host, pool, _ := poolRegistrationFixture(t, ctx, "", false, http.DefaultTransport)
	defer remote.Close()
	defer local.Close()
	defer host.Close()
	first, err := remote.InsertTask(ctx, storage.TaskInsert{Project: pool.Project, Title: "first", Reporter: "test"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan storage.WorkerRun, 3)
	var followUpAttempts atomic.Int32
	ready := make(chan struct{})
	close(ready)
	open := func(openCtx context.Context, run storage.WorkerRun, sink conversation.Sink) (providers.Session, error) {
		if run.NativeSessionID != "" {
			followUpAttempts.Add(1)
			return nil, errors.New("follow-up provider unavailable")
		}
		if err := sink(openCtx, conversation.Event{Kind: "session_ready", SessionID: "pool-native"}); err != nil {
			return nil, err
		}
		started <- run
		return &poolFixtureSession{done: make(chan struct{}), sink: sink, started: make(chan string, 1), release: ready}, nil
	}
	poolCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	var watchDone chan struct{}
	if streamed {
		watchDone = make(chan struct{})
		go func() { defer close(watchDone); WatchAssignments(poolCtx, local, client) }()
	}
	go func() {
		defer close(done)
		done <- RunPool(poolCtx, PoolConfig{Store: local, Client: client, PoolID: pool.ID, Open: open, StreamAssignments: streamed, PollInterval: 10 * time.Millisecond, HeartbeatInterval: 20 * time.Millisecond})
	}()
	defer func() {
		stop()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("pool did not stop")
		}
		if watchDone != nil {
			<-watchDone
		}
	}()
	wait := func(label string, condition func() bool) {
		t.Helper()
		for !condition() {
			select {
			case e := <-done:
				t.Fatalf("pool stopped waiting for %s: %v", label, e)
			case <-ctx.Done():
				t.Fatalf("timed out waiting for %s", label)
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	wait("presence", func() bool {
		p, e := remote.Presence(ctx, pool.Project)
		return e == nil && len(p) == 1 && p[0].AutoAssign
	})
	if err := remote.ReconcileAssignments(ctx, time.Now().Add(31*time.Second)); err != nil {
		t.Fatal(err)
	}
	var firstRun storage.WorkerRun
	select {
	case firstRun = <-started:
	case <-ctx.Done():
		t.Fatal("first assignment not started")
	}
	wait("first turn", func() bool {
		events, e := remote.ConversationEvents(ctx, pool.Project, firstRun.ConversationID, 0, 100)
		if e != nil {
			return false
		}
		for _, event := range events {
			if event.Event.Kind == "turn_completed" {
				return true
			}
		}
		return false
	})
	detail, err := remote.Task(ctx, pool.Project, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	review := "Review result"
	if _, err := remote.UpdateTaskWorkflow(ctx, pool.Project, first.ID, storage.TaskWorkflowUpdate{Status: "user_review", ReviewAction: &review, Changeset: json.RawMessage("null")}, detail.Task.OwnerOrigin); err != nil {
		t.Fatal(err)
	}
	wait("slot release", func() bool {
		slots, e := local.WorkerPoolSlots(ctx, pool.ID)
		return e == nil && len(slots) == 1 && slots[0].RunID == ""
	})
	followID := uuid.NewString()
	if err := client.Enqueue(ctx, pool.Project, firstRun.ConversationID, followID, conversation.Command{Kind: "prompt", Text: "follow up"}); err != nil {
		t.Fatal(err)
	}
	wait("failed follow-up", func() bool { return followUpAttempts.Load() > 0 })
	time.Sleep(200 * time.Millisecond)
	if got := followUpAttempts.Load(); got != 1 {
		t.Fatalf("follow-up retried %d times during backoff", got)
	}
	wait("follow-up retry after backoff", func() bool { return followUpAttempts.Load() >= 2 })
	second, err := remote.InsertTask(ctx, storage.TaskInsert{Project: pool.Project, Title: "second", Reporter: "test"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	wait("idle presence", func() bool {
		p, e := remote.Presence(ctx, pool.Project)
		if e != nil {
			return false
		}
		for _, agent := range p {
			if agent.AutoAssign && !agent.Busy {
				return true
			}
		}
		return false
	})
	if err := remote.ReconcileAssignments(ctx, time.Now().Add(31*time.Second)); err != nil {
		t.Fatal(err)
	}
	var secondRun storage.WorkerRun
	select {
	case secondRun = <-started:
	case <-ctx.Done():
		t.Fatal("new assignment starved by follow-up")
	}
	if secondRun.ConversationID == firstRun.ConversationID {
		t.Fatal("follow-up was mistaken for new work")
	}
	task, err := remote.Task(ctx, pool.Project, second.ID)
	if err != nil || task.Task.OwnerOrigin == nil || task.Task.Status != "in_progress" {
		t.Fatalf("second assignment: %+v %v", task, err)
	}
	commands, err := remote.ConversationCommands(ctx, pool.Project, firstRun.ConversationID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	pending := false
	for _, cmd := range commands {
		if cmd.ID == followID && (cmd.State == "queued" || cmd.State == "claimed") {
			pending = true
		}
	}
	if !pending {
		t.Fatalf("failed follow-up lost: %+v", commands)
	}
}
