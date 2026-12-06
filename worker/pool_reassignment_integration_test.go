package worker

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nitecon/amux/conversation"
	"github.com/nitecon/amux/providers"
	"github.com/nitecon/amux/storage"
)

func TestPoolReassignedTaskResumesExistingNativeSession(t *testing.T) {
	setupCtx := t.Context()
	remote, local, client, host, pool, _ := poolRegistrationFixture(t, setupCtx, "", false, http.DefaultTransport)
	defer remote.Close()
	defer local.Close()
	defer host.Close()
	defer host.Config.Handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	task, err := remote.InsertTask(setupCtx, storage.TaskInsert{Project: pool.Project, Title: "Reassigned task", Reporter: "fixture"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	sessions := make(chan *poolFixtureSession, 2)
	opened := make(chan storage.WorkerRun, 2)
	open := func(ctx context.Context, run storage.WorkerRun, sink conversation.Sink) (providers.Session, error) {
		release := make(chan struct{})
		close(release)
		session := &poolFixtureSession{done: make(chan struct{}), sink: sink, started: make(chan string, 1), release: release}
		if err := sink(ctx, conversation.Event{Kind: "session_ready", SessionID: "pool-native"}); err != nil {
			return nil, err
		}
		opened <- run
		sessions <- session
		return session, nil
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	poolCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		defer close(done)
		done <- RunPool(poolCtx, PoolConfig{Store: local, Client: client, PoolID: pool.ID, Open: open, PollInterval: 10 * time.Millisecond, HeartbeatInterval: 20 * time.Millisecond})
	}()
	defer func() {
		stop()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			stacks := make([]byte, 1<<20)
			n := runtime.Stack(stacks, true)
			t.Errorf("pool shutdown timed out; goroutines:\n%s", stacks[:n])
		}
	}()
	wait := func(name string, check func() (bool, error)) {
		t.Helper()
		for {
			ok, err := check()
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if ok {
				return
			}
			select {
			case err := <-done:
				t.Fatalf("pool stopped during %s: %v", name, err)
			case <-ctx.Done():
				t.Fatalf("waiting for %s: %v", name, ctx.Err())
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	wait("presence", func() (bool, error) { p, err := remote.Presence(ctx, pool.Project); return len(p) > 0, err })
	if err := remote.ReconcileAssignments(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	wait("first provider", func() (bool, error) { return len(opened) > 0, nil })
	first := <-opened
	firstSession := <-sessions
	select {
	case <-firstSession.started:
	case <-ctx.Done():
		t.Fatal("first prompt missing")
	}
	wait("native session persisted", func() (bool, error) {
		c, err := client.Conversation(ctx, pool.Project, first.ConversationID)
		return err == nil && c.NativeSessionID == "pool-native", err
	})
	detail, err := remote.Task(ctx, pool.Project, task.ID)
	if err != nil || detail.Task.OwnerOrigin == nil {
		t.Fatalf("owner: %+v %v", detail, err)
	}
	action := "Review submitted work"
	if _, err := remote.UpdateTaskWorkflow(ctx, pool.Project, task.ID, storage.TaskWorkflowUpdate{Status: "user_review", ReviewAction: &action, Changeset: json.RawMessage("null")}, detail.Task.OwnerOrigin); err != nil {
		t.Fatal(err)
	}
	wait("slot released", func() (bool, error) {
		slots, err := local.WorkerPoolSlots(ctx, pool.ID)
		return err == nil && len(slots) == 1 && slots[0].RunID == "", err
	})
	history, err := local.WorkerRun(ctx, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.ResumeTask(ctx, pool.Project, task.ID); err != nil {
		t.Fatal(err)
	}
	wait("idle owner", func() (bool, error) {
		p, err := remote.Presence(ctx, pool.Project)
		for _, v := range p {
			if v.State == "idle" && !v.Busy && v.AutoAssign {
				return true, nil
			}
		}
		return false, err
	})
	if err := remote.ReconcileAssignments(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	wait("reassigned provider", func() (bool, error) { return len(opened) > 0, nil })
	second := <-opened
	secondSession := <-sessions
	if second.ID == first.ID || second.ConversationID != first.ConversationID || second.NativeSessionID != "pool-native" || second.Owner.SessionID != first.Owner.SessionID || second.Owner.InstanceID == first.Owner.InstanceID {
		t.Fatalf("wrong resumed run: first=%+v second=%+v", first, second)
	}
	select {
	case prompt := <-secondSession.started:
		if !strings.Contains(prompt, task.ID) {
			t.Fatalf("reassignment prompt: %q", prompt)
		}
	case <-ctx.Done():
		t.Fatal("reassignment prompt missing")
	}
	saved, err := local.WorkerRun(ctx, first.ID)
	if err != nil || !reflect.DeepEqual(saved, history) {
		t.Fatalf("history changed: before=%+v after=%+v error=%v", history, saved, err)
	}
}
