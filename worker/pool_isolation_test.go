package worker

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/conversation"
	"github.com/nitecon/amux/providers"
	"github.com/nitecon/amux/storage"
)

type pauseFailedSlotOmission struct {
	base             http.RoundTripper
	source           string
	entered, release chan struct{}
	once             sync.Once
}

type failedPoolSession struct {
	*poolFixtureSession
	err error
}

func (s failedPoolSession) Err() error { return s.err }

func (p *pauseFailedSlotOmission) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.Method == http.MethodPost && strings.HasSuffix(request.URL.Path, "/worker-presence") {
		forward, body, err := captureRequestBody(request)
		if err != nil {
			return nil, err
		}
		var report storage.PresenceReport
		if err = json.Unmarshal(body, &report); err != nil {
			return nil, err
		}
		if report.Source == p.source && len(report.Agents) == 0 {
			p.once.Do(func() { close(p.entered); <-p.release })
		}
		request = forward
	}
	return p.base.RoundTrip(request)
}

func TestRunPoolIsolatesFailedSlot(t *testing.T) {
	setupCtx := t.Context()
	transport := &pauseFailedSlotOmission{base: http.DefaultTransport, entered: make(chan struct{}), release: make(chan struct{})}
	remote, local, client, host, base, _ := poolRegistrationFixture(t, setupCtx, "", false, transport)
	defer remote.Close()
	defer local.Close()
	defer host.Close()
	defer host.Config.Handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	config := *base
	config.ID, config.SlotCount = uuid.NewString(), 2
	pool, err := local.CreateWorkerPool(setupCtx, config)
	if err != nil {
		t.Fatal(err)
	}
	slots, err := local.WorkerPoolSlots(setupCtx, pool.ID)
	if err != nil || len(slots) != 2 {
		t.Fatalf("slots: %v %v", slots, err)
	}
	tasks := make([]*storage.Task, 2)
	for i, slot := range slots {
		tasks[i], err = remote.InsertTask(setupCtx, storage.TaskInsert{Project: pool.Project, Title: "assigned", Reporter: "test"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = remote.TransitionTask(setupCtx, pool.Project, tasks[i].ID, "in_progress", &slot.Owner); err != nil {
			t.Fatal(err)
		}
		conv, e := remote.CreateConversation(setupCtx, pool.Project, tasks[i].ID, &slot.Owner)
		if e != nil {
			t.Fatal(e)
		}
		run := storage.WorkerRun{ID: uuid.NewString(), Server: host.URL, Project: pool.Project, ConversationID: conv.ID, Directory: pool.Directory, Owner: slot.Owner}
		if err = local.AttachWorkerPoolRun(setupCtx, pool.ID, slot.ID, run); err != nil {
			t.Fatal(err)
		}
		if err = client.Enqueue(setupCtx, pool.Project, conv.ID, uuid.NewString(), conversation.Command{Kind: "prompt", Text: "work"}); err != nil {
			t.Fatal(err)
		}
	}
	transport.source = pool.ID + "/" + slots[1].ID
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	started := make(chan string, 2)
	release := make(chan struct{})
	failed := make(chan struct{})
	failure := errors.New("fixture provider failed")
	var successOpens atomic.Int32
	open := func(openCtx context.Context, run storage.WorkerRun, sink conversation.Sink) (providers.Session, error) {
		if run.Owner.SessionID == slots[1].Owner.SessionID {
			select {
			case <-started:
			case <-openCtx.Done():
				return nil, openCtx.Err()
			}
			close(failed)
			session := &poolFixtureSession{done: make(chan struct{}), sink: sink, started: started, release: release}
			_ = session.Close()
			return failedPoolSession{poolFixtureSession: session, err: failure}, nil
		}
		successOpens.Add(1)
		if err := sink(openCtx, conversation.Event{Kind: "session_ready", SessionID: "pool-native"}); err != nil {
			return nil, err
		}
		return &poolFixtureSession{done: make(chan struct{}), sink: sink, started: started, release: release}, nil
	}
	poolCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		defer close(done)
		done <- RunPool(poolCtx, PoolConfig{Store: local, Client: client, PoolID: pool.ID, Open: open, PollInterval: 10 * time.Millisecond, HeartbeatInterval: 20 * time.Millisecond})
	}()
	defer func() {
		stop()
		select {
		case <-transport.release:
		default:
			close(transport.release)
		}
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("pool did not stop")
		}
	}()
	select {
	case <-failed:
	case <-ctx.Done():
		t.Fatal("provider did not fail after healthy prompt started")
	}
	select {
	case <-transport.entered:
	case <-ctx.Done():
		t.Fatal("failed slot did not reach cleanup")
	}
	select {
	case err := <-done:
		t.Fatalf("healthy slot stopped after sibling failure: %v", err)
	default:
	}
	close(release)
	for {
		conversations, e := remote.TaskConversations(ctx, pool.Project, tasks[0].ID, "", 10)
		if e != nil || len(conversations) != 1 {
			t.Fatalf("healthy conversation: %+v %v", conversations, e)
		}
		events, e := remote.ConversationEvents(ctx, pool.Project, conversations[0].ID, 0, 100)
		if e != nil {
			t.Fatal(e)
		}
		completed := false
		for _, event := range events {
			completed = completed || event.Event.Kind == "turn_completed"
		}
		if completed {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("pool stopped before healthy turn completed: %v", err)
		case <-ctx.Done():
			t.Fatal("healthy turn did not complete")
		case <-time.After(10 * time.Millisecond):
		}
	}
	review := "Review completed work"
	detail, err := remote.Task(ctx, pool.Project, tasks[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = remote.UpdateTaskWorkflow(ctx, pool.Project, tasks[0].ID, storage.TaskWorkflowUpdate{Status: "user_review", ReviewAction: &review, Changeset: json.RawMessage("null")}, detail.Task.OwnerOrigin); err != nil {
		t.Fatal(err)
	}
	for {
		fresh, e := local.WorkerPoolSlots(ctx, pool.ID)
		if e != nil {
			t.Fatal(e)
		}
		if fresh[0].RunID == "" {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("pool stopped: %v", err)
		case <-ctx.Done():
			t.Fatal("healthy slot did not become available")
		case <-time.After(10 * time.Millisecond):
		}
	}
	third, err := remote.InsertTask(ctx, storage.TaskInsert{Project: pool.Project, Title: "subsequent", Reporter: "test"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for successOpens.Load() < 2 {
		if err := remote.ReconcileAssignments(ctx, time.Now().Add(31*time.Second)); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-done:
			t.Fatalf("pool stopped before next assignment: %v", err)
		case <-ctx.Done():
			t.Fatal("healthy slot did not receive next assignment")
		case <-time.After(20 * time.Millisecond):
		}
	}
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("subsequent prompt did not execute")
	}
	task, err := remote.Task(ctx, pool.Project, third.ID)
	if err != nil || task.Task.OwnerOrigin == nil || task.Task.OwnerOrigin.SessionID != slots[0].Owner.SessionID {
		t.Fatalf("subsequent task: %+v %v", task, err)
	}
	stop()
	close(transport.release)
	select {
	case err := <-done:
		if !errors.Is(err, failure) {
			t.Fatalf("pool error = %v", err)
		}
	case <-ctx.Done():
		t.Fatal("pool did not stop")
	}
}
