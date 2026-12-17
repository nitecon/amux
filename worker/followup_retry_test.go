package worker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/providers"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/conversation"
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

type blockConversationStreams struct {
	base  http.RoundTripper
	block atomic.Bool
}

func (t *blockConversationStreams) RoundTrip(request *http.Request) (*http.Response, error) {
	if t.block.Load() && strings.HasSuffix(request.URL.Path, "/stream") {
		return &http.Response{StatusCode: http.StatusServiceUnavailable, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("")), Request: request}, nil
	}
	return t.base.RoundTrip(request)
}

func TestSuccessfulIdleFollowUpBacksOffAndReleasesCapacity(t *testing.T) {
	started := time.Now()
	setupCtx := t.Context()
	transport := &blockConversationStreams{base: http.DefaultTransport}
	remote, local, client, host, pool, _ := poolRegistrationFixture(t, setupCtx, "", false, transport)
	ctx, cancel := context.WithTimeout(setupCtx, 65*time.Second)
	defer cancel()
	defer remote.Close()
	defer local.Close()
	defer host.Close()
	first, err := remote.InsertTask(ctx, storage.TaskInsert{Project: pool.Project, Title: "first", Reporter: "test"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	firstRelease := make(chan struct{})
	neverRelease := make(chan struct{})
	secondRelease := make(chan struct{})
	close(secondRelease)
	firstRun := make(chan storage.WorkerRun, 1)
	followUpRun := make(chan storage.WorkerRun, 2)
	secondRun := make(chan storage.WorkerRun, 1)
	firstStarted := make(chan string, 1)
	followUpStarted := make(chan string, 1)
	secondStarted := make(chan string, 1)
	var nativeOpens, followUpAttempts atomic.Int32
	open := func(openCtx context.Context, run storage.WorkerRun, sink conversation.Sink) (providers.Session, error) {
		if run.NativeSessionID != "" {
			followUpAttempts.Add(1)
			if err := sink(openCtx, conversation.Event{Kind: "session_ready", SessionID: run.NativeSessionID}); err != nil {
				return nil, err
			}
			followUpRun <- run
			return &poolFixtureSession{done: make(chan struct{}), sink: sink, started: followUpStarted, release: neverRelease}, nil
		}
		if nativeOpens.Add(1) == 1 {
			if err := sink(openCtx, conversation.Event{Kind: "session_ready", SessionID: "pool-native"}); err != nil {
				return nil, err
			}
			firstRun <- run
			return &poolFixtureSession{done: make(chan struct{}), sink: sink, started: firstStarted, release: firstRelease}, nil
		}
		if err := sink(openCtx, conversation.Event{Kind: "session_ready", SessionID: "pool-native"}); err != nil {
			return nil, err
		}
		secondRun <- run
		return &poolFixtureSession{done: make(chan struct{}), sink: sink, started: secondStarted, release: secondRelease}, nil
	}
	poolCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	retryTime := time.Now()
	go func() {
		done <- runPool(poolCtx, PoolConfig{Store: local, Client: client, PoolID: pool.ID, Open: open, PollInterval: 10 * time.Millisecond, HeartbeatInterval: 20 * time.Millisecond}, func() time.Time { return retryTime })
	}()
	defer func() {
		stop()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("worker pool did not stop")
		}
	}()
	wait := func(label string, condition func() (bool, error)) {
		t.Helper()
		for {
			ok, err := condition()
			if err != nil {
				t.Fatal(err)
			}
			if ok {
				return
			}
			select {
			case err := <-done:
				t.Fatalf("pool stopped waiting for %s: %v", label, err)
			case <-ctx.Done():
				t.Fatalf("timed out waiting for %s", label)
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	wait("initial presence", func() (bool, error) {
		presence, err := remote.Presence(ctx, pool.Project)
		return err == nil && len(presence) == 1 && presence[0].AutoAssign, err
	})
	if err := remote.ReconcileAssignments(ctx, time.Now().Add(31*time.Second)); err != nil {
		t.Fatal(err)
	}
	var initial storage.WorkerRun
	select {
	case initial = <-firstRun:
	case <-ctx.Done():
		t.Fatal("first assignment did not start")
	}
	select {
	case <-firstStarted:
	case <-ctx.Done():
		t.Fatal("first task prompt did not start")
	}
	close(firstRelease)
	wait("first turn completion", func() (bool, error) {
		events, err := remote.ConversationEvents(ctx, pool.Project, initial.ConversationID, 0, 100)
		if err != nil {
			return false, err
		}
		for _, event := range events {
			if event.Event.Kind == "turn_completed" {
				return true, nil
			}
		}
		return false, nil
	})
	detail, err := remote.Task(ctx, pool.Project, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	review := "Review result"
	if _, err := remote.UpdateTaskWorkflow(ctx, pool.Project, first.ID, storage.TaskWorkflowUpdate{Status: "user_review", ReviewAction: &review, Changeset: json.RawMessage("null")}, detail.Task.OwnerOrigin); err != nil {
		t.Fatal(err)
	}
	wait("first slot release", func() (bool, error) {
		slots, err := local.WorkerPoolSlots(ctx, pool.ID)
		return err == nil && len(slots) == 1 && slots[0].RunID == "", err
	})
	transport.block.Store(true)
	t.Logf("initial task and turn took %s", time.Since(started))
	followUpStartedAt := time.Now()
	followID := uuid.NewString()
	if err := client.Enqueue(ctx, pool.Project, initial.ConversationID, followID, conversation.Command{Kind: "prompt", Text: "pending follow up"}); err != nil {
		t.Fatal(err)
	}
	var resumed storage.WorkerRun
	select {
	case resumed = <-followUpRun:
	case <-ctx.Done():
		t.Fatal("successful follow-up provider did not open")
	}
	wait("idle follow-up capacity release", func() (bool, error) {
		presence, err := remote.Presence(ctx, pool.Project)
		if err != nil {
			return false, err
		}
		for _, agent := range presence {
			if agent.Origin == resumed.Owner && agent.State == "idle" && !agent.Busy && agent.AutoAssign {
				return true, nil
			}
		}
		return false, nil
	})
	if got := followUpAttempts.Load(); got != 1 {
		t.Fatalf("idle follow-up retried without backoff: attempts=%d", got)
	}
	select {
	case text := <-followUpStarted:
		t.Fatalf("follow-up prompt unexpectedly reached provider while stream was blocked: %q", text)
	default:
	}
	commands, err := remote.ConversationCommands(ctx, pool.Project, initial.ConversationID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	pending := false
	for _, command := range commands {
		if command.ID == followID && command.State == "queued" {
			pending = true
		}
	}
	if !pending {
		t.Fatalf("no-progress timeout changed pending command state: %+v", commands)
	}
	observationDeadline := time.NewTimer(500 * time.Millisecond)
	defer observationDeadline.Stop()
	observationTick := time.NewTicker(50 * time.Millisecond)
	defer observationTick.Stop()
	for {
		if got := followUpAttempts.Load(); got != 1 {
			t.Fatalf("no-progress follow-up reopened during retry backoff: attempts=%d", got)
		}
		presence, err := remote.Presence(ctx, pool.Project)
		if err != nil {
			t.Fatal(err)
		}
		idle := false
		for _, agent := range presence {
			if agent.Origin == resumed.Owner && agent.State == "idle" && !agent.Busy && agent.AutoAssign {
				idle = true
			}
		}
		if !idle {
			t.Fatalf("capacity stopped being available during no-progress backoff: %+v", presence)
		}
		commands, err := remote.ConversationCommands(ctx, pool.Project, initial.ConversationID, 0, 100)
		if err != nil {
			t.Fatal(err)
		}
		queued := false
		for _, command := range commands {
			if command.ID == followID && command.State == "queued" {
				queued = true
			}
		}
		if !queued {
			t.Fatalf("no-progress backoff changed pending command state: %+v", commands)
		}
		select {
		case <-observationDeadline.C:
			goto observedBackoff
		case <-ctx.Done():
			t.Fatal("timed out observing no-progress retry backoff")
		case <-observationTick.C:
		}
	}

observedBackoff:
	transport.block.Store(false)
	second, err := remote.InsertTask(ctx, storage.TaskInsert{Project: pool.Project, Title: "second", Reporter: "test"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.ReconcileAssignments(ctx, time.Now().Add(31*time.Second)); err != nil {
		t.Fatal(err)
	}
	t.Logf("follow-up timeout and backoff observation took %s", time.Since(followUpStartedAt))
	var next storage.WorkerRun
	select {
	case next = <-secondRun:
	case <-ctx.Done():
		diagnostic, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		task, taskErr := remote.Task(diagnostic, pool.Project, second.ID)
		presence, presenceErr := remote.Presence(diagnostic, pool.Project)
		slots, slotsErr := local.WorkerPoolSlots(diagnostic, pool.ID)
		t.Logf("later assignment after %s: task=%+v taskErr=%v presence=%+v presenceErr=%v slots=%+v slotsErr=%v followUpAttempts=%d nativeOpens=%d", time.Since(started), task, taskErr, presence, presenceErr, slots, slotsErr, followUpAttempts.Load(), nativeOpens.Load())
		t.Fatal("later task did not run after follow-up timeout")
	}
	if next.ConversationID == initial.ConversationID {
		t.Fatal("later task reused the pending follow-up conversation")
	}
	select {
	case <-secondStarted:
	case <-ctx.Done():
		t.Fatal("later task prompt did not start")
	}
	task, err := remote.Task(ctx, pool.Project, second.ID)
	if err != nil || task.Task.Status != "in_progress" || task.Task.OwnerOrigin == nil {
		t.Fatalf("later task ownership/status: %+v err=%v", task, err)
	}
	if got := followUpAttempts.Load(); got != 1 {
		t.Fatalf("pending follow-up restarted instead of allowing later task: attempts=%d", got)
	}
}

func testFailedFollowUpDoesNotStarveAssignments(t *testing.T, streamed bool) {
	t.Helper()
	startedAt := time.Now()
	remote, local, client, host, pool, _ := poolRegistrationFixture(t, t.Context(), "", false, http.DefaultTransport)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	defer remote.Close()
	defer local.Close()
	defer host.Close()
	first, err := remote.InsertTask(ctx, storage.TaskInsert{Project: pool.Project, Title: "first", Reporter: "test"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan storage.WorkerRun, 3)
	failedRuns := make(chan storage.WorkerRun, 2)
	var followUpAttempts atomic.Int32
	ready := make(chan struct{})
	close(ready)
	open := func(openCtx context.Context, run storage.WorkerRun, sink conversation.Sink) (providers.Session, error) {
		if run.NativeSessionID != "" {
			select {
			case failedRuns <- run:
			case <-openCtx.Done():
				return nil, openCtx.Err()
			}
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
	var retryNanos atomic.Int64
	retryNanos.Store(time.Now().UnixNano())
	if streamed {
		watchDone = make(chan struct{})
		go func() { defer close(watchDone); WatchAssignments(poolCtx, local, client) }()
	}
	go func() {
		defer close(done)
		done <- runPool(poolCtx, PoolConfig{Store: local, Client: client, PoolID: pool.ID, Open: open, StreamAssignments: streamed, PollInterval: 10 * time.Millisecond, HeartbeatInterval: 20 * time.Millisecond}, func() time.Time { return time.Unix(0, retryNanos.Load()) })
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
	firstFailure := <-failedRuns
	time.Sleep(200 * time.Millisecond)
	if got := followUpAttempts.Load(); got != 1 {
		t.Fatalf("follow-up retried %d times during backoff", got)
	}
	wait("failed follow-up releases capacity", func() bool {
		p, e := remote.Presence(ctx, pool.Project)
		if e != nil {
			return false
		}
		for _, agent := range p {
			if agent.Origin == firstFailure.Owner && agent.State == "idle" && agent.AutoAssign && !agent.Busy {
				return true
			}
		}
		return false
	})
	retryNanos.Add(int64(2 * time.Second))
	wait("follow-up retry after backoff", func() bool { return followUpAttempts.Load() >= 2 })
	secondFailure := <-failedRuns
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
			if agent.Origin == secondFailure.Owner && agent.State == "idle" && agent.AutoAssign && !agent.Busy {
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
		diagnostic, stopDiagnostic := context.WithTimeout(t.Context(), 2*time.Second)
		defer stopDiagnostic()
		task, taskErr := remote.Task(diagnostic, pool.Project, second.ID)
		presence, presenceErr := remote.Presence(diagnostic, pool.Project)
		slots, slotsErr := local.WorkerPoolSlots(diagnostic, pool.ID)
		saved, savedErr := local.WorkerRun(diagnostic, firstRun.ID)
		t.Logf("assignment timeout after %s: task=%+v taskErr=%v presence=%+v presenceErr=%v slots=%+v slotsErr=%v saved=%+v savedErr=%v attempts=%d", time.Since(startedAt), task, taskErr, presence, presenceErr, slots, slotsErr, saved, savedErr, followUpAttempts.Load())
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
