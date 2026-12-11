package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/conversation"
	"github.com/nitecon/amux/providers"
	"github.com/nitecon/amux/storage"
)

// holdAppendTransport stalls one conversation's history uploads while leaving
// task, presence, assignment and other conversation requests untouched.
type holdAppendTransport struct {
	base     http.RoundTripper
	mu       sync.Mutex
	path     string
	held     chan struct{}
	attempts int
}

func (t *holdAppendTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.HasSuffix(r.URL.Path, "/append") {
		t.mu.Lock()
		held := t.held
		if !strings.Contains(r.URL.Path, t.path) {
			held = nil
		}
		if held != nil {
			t.attempts++
		}
		t.mu.Unlock()
		if held != nil {
			select {
			case <-held:
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
		}
	}
	return t.base.RoundTrip(r)
}

// A Claude task leaves a streamed-output journal behind. The slot must return
// to the pool and take the next task while that history is still uploading.
func TestClaudePoolSlotTakesNextTaskWhileSubmittedHistoryUploads(t *testing.T) {
	setupCtx := t.Context()
	transport := &holdAppendTransport{base: http.DefaultTransport}
	remote, local, client, host, codexPool, _ := poolRegistrationFixture(t, setupCtx, "", false, transport)
	pool, err := local.CreateWorkerPool(setupCtx, storage.WorkerPool{
		ID: uuid.NewString(), Server: host.URL, Project: codexPool.Project, Directory: t.TempDir(),
		Provider: "claude", OS: codexPool.OS, SlotCount: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	first, err := remote.InsertTask(setupCtx, storage.TaskInsert{Project: pool.Project, Title: "Submitted task", Reporter: "fixture"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	sessions := make(chan *poolFixtureSession, 3)
	release := make(chan struct{})
	defer close(release)
	open := func(ctx context.Context, run storage.WorkerRun, sink conversation.Sink) (providers.Session, error) {
		if run.Owner.Provider != "claude" {
			return nil, fmt.Errorf("opened provider %q", run.Owner.Provider)
		}
		session := &poolFixtureSession{done: make(chan struct{}), sink: sink, started: make(chan string, 1), release: release}
		if err := sink(ctx, conversation.Event{Kind: "session_ready", SessionID: "pool-native"}); err != nil {
			return nil, err
		}
		sessions <- session
		return session, nil
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	var stop context.CancelFunc
	done := make(chan error, 1)
	stopped := true
	startPool := func() {
		var poolCtx context.Context
		poolCtx, stop = context.WithCancel(ctx)
		stopped = false
		go func() {
			done <- RunPool(poolCtx, PoolConfig{Store: local, Client: client, PoolID: pool.ID, Open: open, PollInterval: 10 * time.Millisecond, HeartbeatInterval: 20 * time.Millisecond})
		}()
	}
	startPool()
	stopPool := func() {
		if stopped {
			return
		}
		stopped = true
		stop()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("pool stopped with %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Error("worker pool did not stop")
		}
	}
	defer stopPool()
	waitFor := func(label string, limit time.Duration, condition func() (bool, error)) {
		t.Helper()
		deadline := time.After(limit)
		for {
			ok, err := condition()
			if err != nil {
				t.Fatalf("waiting for %s: %v", label, err)
			}
			if ok {
				return
			}
			select {
			case <-deadline:
				t.Fatalf("timed out after %s waiting for %s", limit, label)
			case err := <-done:
				t.Fatalf("pool exited waiting for %s: %v", label, err)
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	waitFor("idle slot presence", 10*time.Second, func() (bool, error) {
		presence, err := remote.Presence(ctx, pool.Project)
		return len(presence) == 1 && presence[0].State == "idle", err
	})
	if err = remote.ReconcileAssignments(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	var firstSession *poolFixtureSession
	select {
	case firstSession = <-sessions:
	case <-ctx.Done():
		t.Fatal("first task did not open a provider session")
	}
	select {
	case <-firstSession.started:
	case <-ctx.Done():
		t.Fatal("first prompt did not start")
	}
	conversations, err := remote.TaskConversations(ctx, pool.Project, first.ID, "", 10)
	if err != nil || len(conversations) != 1 {
		t.Fatalf("first conversations=%+v err=%v", conversations, err)
	}
	firstConversation := conversations[0].ID
	firstRun, err := local.ConversationWorkerRunID(ctx, pool.Server, pool.Project, firstConversation)
	if err != nil || firstRun == "" {
		t.Fatalf("first run=%q err=%v", firstRun, err)
	}
	waitFor("startup journal upload", 10*time.Second, func() (bool, error) {
		entries, err := local.WorkerOutbox(ctx, firstRun, 1)
		return len(entries) == 0, err
	})

	// The gateway stops accepting history while the provider keeps streaming.
	transport.mu.Lock()
	transport.path = "/conversations/" + firstConversation + "/"
	transport.held = make(chan struct{})
	held := transport.held
	transport.mu.Unlock()
	const fragments = 40
	for i := range fragments {
		if err := firstSession.sink(ctx, conversation.Event{Kind: "text_delta", SessionID: "pool-native", MessageID: "answer", Text: fmt.Sprintf("fragment %d ", i)}); err != nil {
			t.Fatal(err)
		}
	}
	detail, err := remote.Task(ctx, pool.Project, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	busyOwner := *detail.Task.OwnerOrigin
	review := "Accept the submitted result."
	if _, err = remote.UpdateTaskWorkflow(ctx, pool.Project, first.ID, storage.TaskWorkflowUpdate{
		Status: "user_review", ReviewAction: &review, Changeset: json.RawMessage("null"),
	}, detail.Task.OwnerOrigin); err != nil {
		t.Fatal(err)
	}
	submitted := time.Now()

	// Run's shutdown allows five seconds for its final flush; anything beyond
	// that would be the slot waiting for the history upload.
	waitFor("idle slot presence after submission", 12*time.Second, func() (bool, error) {
		slots, err := local.WorkerPoolSlots(ctx, pool.ID)
		if err != nil || len(slots) != 1 || slots[0].RunID != "" {
			return false, err
		}
		presence, err := remote.Presence(ctx, pool.Project)
		if err != nil {
			return false, err
		}
		for _, agent := range presence {
			if agent.Origin == slots[0].Owner && agent.State == "idle" && !agent.Busy && agent.AutoAssign {
				return true, nil
			}
		}
		return false, nil
	})
	t.Logf("slot reported idle %s after submission with history upload stalled", time.Since(submitted).Round(time.Millisecond))
	presence, err := remote.Presence(ctx, pool.Project)
	if err != nil {
		t.Fatal(err)
	}
	for _, agent := range presence {
		if agent.Origin == busyOwner && (agent.State != "gone" || agent.Busy) {
			t.Fatalf("ended execution presence = state %q busy %v, want gone and not busy", agent.State, agent.Busy)
		}
	}
	second, err := remote.InsertTask(ctx, storage.TaskInsert{Project: pool.Project, Title: "Next task", Reporter: "fixture"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = remote.ReconcileAssignments(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	var secondSession *poolFixtureSession
	select {
	case secondSession = <-sessions:
	case <-time.After(10 * time.Second):
		t.Fatal("next task was not started while the submitted history was uploading")
	}
	select {
	case <-secondSession.started:
	case <-time.After(10 * time.Second):
		t.Fatal("next prompt did not start")
	}
	next, err := remote.Task(ctx, pool.Project, second.ID)
	if err != nil || next.Task.OwnerOrigin == nil || next.Task.OwnerOrigin.Provider != "claude" || next.Task.Status != "in_progress" {
		t.Fatalf("next task=%+v err=%v", next, err)
	}
	transport.mu.Lock()
	attempts := transport.attempts
	transport.mu.Unlock()
	entries, err := local.WorkerOutbox(ctx, firstRun, 1000)
	if err != nil {
		t.Fatal(err)
	}
	pending := len(entries)
	if attempts == 0 || pending < fragments {
		t.Fatalf("history upload was not stalled: attempts=%d pending=%d", attempts, pending)
	}

	// A client restart during the upload must not strand the history: the slot
	// is no longer attached to the finished run, so it resumes the upload itself.
	stopPool()
	startPool()
	select {
	case <-sessions:
	case <-time.After(10 * time.Second):
		t.Fatal("restarted pool did not resume the next task")
	}

	// The stalled history is still delivered, in order, once the gateway accepts it.
	close(held)
	transport.mu.Lock()
	transport.held = nil
	transport.mu.Unlock()
	waitFor("submitted history upload", 15*time.Second, func() (bool, error) {
		events, err := remote.ConversationEvents(ctx, pool.Project, firstConversation, 0, 1000)
		if err != nil {
			return false, err
		}
		seen := 0
		for _, event := range events {
			if event.Event.Kind == "text_delta" {
				if event.Event.Text != fmt.Sprintf("fragment %d ", seen) {
					return false, fmt.Errorf("fragment %d arrived as %q", seen, event.Event.Text)
				}
				seen++
			}
		}
		return seen == fragments, nil
	})
}
