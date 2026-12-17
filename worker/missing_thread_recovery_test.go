package worker

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/providers"
	"github.com/nitecon/amux/providers/claude"
	"github.com/nitecon/amux/providers/codex"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/conversation"
)

func TestMissingThreadRecoveryRetainsTaskHistoryAfterLostAcknowledgement(t *testing.T) {
	for _, provider := range []string{"codex", "claude"} {
		t.Run(provider, func(t *testing.T) { testMissingThreadRecovery(t, provider) })
	}
}

func testMissingThreadRecovery(t *testing.T, provider string) {
	var attempts atomic.Int32
	remote, local, client, run, thread := lifecycleGatewayProviderFixture(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/restart-missing-session") && attempts.Add(1) == 1 {
				result := httptest.NewRecorder()
				next.ServeHTTP(result, r)
				if result.Code != http.StatusOK {
					t.Errorf("first restart: %d %s", result.Code, result.Body.String())
				}
				http.Error(w, "lost response", http.StatusServiceUnavailable)
				return
			}
			next.ServeHTTP(w, r)
		})
	}, provider)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if _, err := local.QueueWorkerEvent(ctx, run.ID, conversation.Event{Kind: "session_ready", SessionID: "missing-native"}); err != nil {
		t.Fatal(err)
	}
	if _, err := local.QueueWorkerEvent(ctx, run.ID, conversation.Event{Kind: "text_delta", SessionID: "missing-native", Text: "important prior result"}); err != nil {
		t.Fatal(err)
	}
	if err := Flush(ctx, local, client, run.ID); err != nil {
		t.Fatal(err)
	}
	command := uuid.NewString()
	if err := client.Enqueue(ctx, run.Project, thread.ID, command, conversation.Command{Kind: "prompt", Text: "continue work"}); err != nil {
		t.Fatal(err)
	}
	prompts := make(chan string, 1)
	var opens atomic.Int32
	workerCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		done <- Run(workerCtx, Config{Store: local, Client: client, RunID: run.ID, Open: func(ctx context.Context, current storage.WorkerRun, sink conversation.Sink) (providers.Session, error) {
			switch opens.Add(1) {
			case 1:
				if current.NativeSessionID != "missing-native" {
					return nil, errors.New("wrong original binding")
				}
				if provider == "claude" {
					return nil, claude.ErrMissingSession
				}
				return nil, codex.ErrMissingThread
			case 2:
				if current.NativeSessionID != "" {
					return nil, errors.New("replacement not fresh")
				}
				if err := sink(ctx, conversation.Event{Kind: "session_ready", SessionID: "context-native"}); err != nil {
					return nil, err
				}
				return &contextPromptSession{waitingPresenceSession: waitingPresenceSession{done: make(chan struct{})}, prompts: prompts, sink: sink}, nil
			default:
				return nil, errors.New("extra provider start")
			}
		}})
	}()
	select {
	case prompt := <-prompts:
		if !strings.Contains(prompt, "important prior result") || !strings.Contains(prompt, "continue work") {
			t.Fatalf("missing replay context: %s", prompt)
		}
	case err := <-done:
		t.Fatalf("worker stopped: %v", err)
	case <-ctx.Done():
		t.Fatal("prompt timeout")
	}
	waitLifecycle(t, ctx, func() bool {
		c, e := remote.Conversation(ctx, run.Project, thread.ID)
		return e == nil && c.NativeSessionID == "context-native"
	})
	events, err := client.ConversationEvents(ctx, run.Project, thread.ID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range events {
		if e.Event.SessionID == "missing-native" && e.Event.Text == "important prior result" {
			found = true
		}
	}
	if !found || attempts.Load() < 2 {
		t.Fatalf("history/retry lost: history=%v attempts=%d", found, attempts.Load())
	}
	stop()
	select {
	case err := <-done:
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("worker shutdown timeout")
	}
}

func TestOtherProviderStartFailureDoesNotRecover(t *testing.T) {
	remote, local, client, run, thread := lifecycleGatewayFixture(t, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if _, err := local.QueueWorkerEvent(ctx, run.ID, conversation.Event{Kind: "session_ready", SessionID: "saved-native"}); err != nil {
		t.Fatal(err)
	}
	if err := Flush(ctx, local, client, run.ID); err != nil {
		t.Fatal(err)
	}
	failure := errors.New("unrelated provider failure")
	if err := Run(ctx, Config{Store: local, Client: client, RunID: run.ID, Open: func(context.Context, storage.WorkerRun, conversation.Sink) (providers.Session, error) {
		return nil, failure
	}}); !errors.Is(err, failure) {
		t.Fatalf("failure: %v", err)
	}
	saved, err := remote.Conversation(ctx, run.Project, thread.ID)
	if err != nil || saved.NativeSessionID != "saved-native" {
		t.Fatalf("binding changed: %+v %v", saved, err)
	}
}

func TestRestartJournalReplayAndBootstrapSurviveWorkerRestart(t *testing.T) {
	_, _, client, run, thread := lifecycleGatewayFixture(t, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	journalPath := filepath.Join(t.TempDir(), "recovery.db")
	local, err := storage.Open(ctx, journalPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { local.Close() }()
	if err := local.SaveWorkerRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	for _, event := range []conversation.Event{
		{Kind: "session_ready", SessionID: "old-native"},
		{Kind: "text_delta", SessionID: "old-native", Text: "preserved before crash"},
	} {
		if _, err := local.QueueWorkerEvent(ctx, run.ID, event); err != nil {
			t.Fatal(err)
		}
	}
	if err := Flush(ctx, local, client, run.ID); err != nil {
		t.Fatal(err)
	}
	saved, err := local.WorkerRun(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err = local.StageMissingWorkerThreadRestart(ctx, *saved); err != nil {
		t.Fatal(err)
	}
	entries, err := local.WorkerOutbox(ctx, run.ID, 100)
	if err != nil || len(entries) != 1 {
		t.Fatalf("restart journal: %+v %v", entries, err)
	}
	// The gateway commits, but the process exits before the local acknowledgement.
	if _, err = client.Publish(ctx, *saved, entries[0]); err != nil {
		t.Fatal(err)
	}
	if err = local.Close(); err != nil {
		t.Fatal(err)
	}
	local, err = storage.Open(ctx, journalPath)
	if err != nil {
		t.Fatal(err)
	}
	if err = Flush(ctx, local, client, run.ID); err != nil {
		t.Fatalf("replay restart: %v", err)
	}
	saved, err = local.WorkerRun(ctx, run.ID)
	if err != nil || saved.NativeSessionID != "" {
		t.Fatalf("restart did not clear local binding: %+v %v", saved, err)
	}
	if ok, err := missingThreadRestarted(ctx, client, saved); err != nil || !ok {
		t.Fatalf("durable recovery missing: %v %v", ok, err)
	}
	if _, err = local.QueueWorkerEvent(ctx, run.ID, conversation.Event{Kind: "session_ready", SessionID: "replacement"}); err != nil {
		t.Fatal(err)
	}
	if err = Flush(ctx, local, client, run.ID); err != nil {
		t.Fatal(err)
	}
	if err = local.Close(); err != nil {
		t.Fatal(err)
	}
	local, err = storage.Open(ctx, journalPath)
	if err != nil {
		t.Fatal(err)
	}
	saved, err = local.WorkerRun(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	text, _, err := preloadConversation(ctx, client, saved, nil)
	if err != nil || !strings.Contains(text, "preserved before crash") {
		t.Fatalf("restart after bind lost bootstrap: %q %v", text, err)
	}
	if _, err = local.QueueWorkerEvent(ctx, run.ID, conversation.Event{Kind: "turn_completed", SessionID: "replacement", Status: "end_turn"}); err != nil {
		t.Fatal(err)
	}
	if err = Flush(ctx, local, client, run.ID); err != nil {
		t.Fatal(err)
	}
	text, _, err = preloadConversation(ctx, client, saved, nil)
	if err != nil || text != "" {
		t.Fatalf("completed recovery replayed again: %q %v", text, err)
	}
	if thread.ID != saved.ConversationID {
		t.Fatal("task identity changed")
	}
}

func TestRecoveredEmptyFollowUpRunsAfterJournalReopen(t *testing.T) {
	_, _, client, run, thread := lifecycleGatewayFixture(t, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	journalPath := filepath.Join(t.TempDir(), "followup.db")
	local, err := storage.Open(ctx, journalPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { local.Close() }()
	if err = local.SaveWorkerRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	for _, event := range []conversation.Event{
		{Kind: "session_ready", SessionID: "old-native"},
		{Kind: "text_delta", SessionID: "old-native", Text: "followup recovery history"},
	} {
		if _, err = local.QueueWorkerEvent(ctx, run.ID, event); err != nil {
			t.Fatal(err)
		}
	}
	if err = Flush(ctx, local, client, run.ID); err != nil {
		t.Fatal(err)
	}
	saved, err := local.WorkerRun(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err = local.StageMissingWorkerThreadRestart(ctx, *saved); err != nil {
		t.Fatal(err)
	}
	if err = Flush(ctx, local, client, run.ID); err != nil {
		t.Fatal(err)
	}
	if err = local.Close(); err != nil {
		t.Fatal(err)
	}
	local, err = storage.Open(ctx, journalPath)
	if err != nil {
		t.Fatal(err)
	}
	if err = client.Enqueue(ctx, run.Project, thread.ID, uuid.NewString(), conversation.Command{Kind: "prompt", Text: "follow up"}); err != nil {
		t.Fatal(err)
	}
	prompts := make(chan string, 1)
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, Config{Store: local, Client: client, RunID: run.ID, followUp: true, Open: func(ctx context.Context, current storage.WorkerRun, sink conversation.Sink) (providers.Session, error) {
			if current.NativeSessionID != "" {
				return nil, errors.New("replacement must start fresh")
			}
			if err := sink(ctx, conversation.Event{Kind: "session_ready", SessionID: "context-native"}); err != nil {
				return nil, err
			}
			return &contextPromptSession{waitingPresenceSession: waitingPresenceSession{done: make(chan struct{})}, prompts: prompts, sink: sink}, nil
		}})
	}()
	select {
	case prompt := <-prompts:
		if !strings.Contains(prompt, "followup recovery history") {
			t.Fatalf("missing history: %s", prompt)
		}
	case err := <-done:
		t.Fatalf("followup stopped before opening: %v", err)
	case <-ctx.Done():
		t.Fatal("followup timed out")
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("followup did not finish")
	}
}

func TestPoolDiscoversRecoveredEmptyFollowUp(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	remote, local, client, _, pool, slot := poolRegistrationFixture(t, ctx, "", false, http.DefaultTransport)
	task, err := remote.InsertTask(ctx, storage.TaskInsert{Project: pool.Project, Title: "pool recovery", Reporter: "test"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = remote.TransitionTask(ctx, pool.Project, task.ID, "in_progress", &slot.Owner); err != nil {
		t.Fatal(err)
	}
	thread, err := client.CreateConversation(ctx, pool.Project, task.ID, slot.Owner)
	if err != nil {
		t.Fatal(err)
	}
	run := storage.WorkerRun{ID: uuid.NewString(), Server: pool.Server, Project: pool.Project, ConversationID: thread.ID, Directory: pool.Directory, Owner: slot.Owner, ThreadGeneration: thread.Generation}
	if err = local.SaveWorkerRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	for _, event := range []conversation.Event{{Kind: "session_ready", SessionID: "old-native"}, {Kind: "text_delta", SessionID: "old-native", Text: "pool retained context"}} {
		if _, err = local.QueueWorkerEvent(ctx, run.ID, event); err != nil {
			t.Fatal(err)
		}
	}
	if err = Flush(ctx, local, client, run.ID); err != nil {
		t.Fatal(err)
	}
	saved, err := local.WorkerRun(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err = local.StageMissingWorkerThreadRestart(ctx, *saved); err != nil {
		t.Fatal(err)
	}
	if err = Flush(ctx, local, client, run.ID); err != nil {
		t.Fatal(err)
	}
	if err = client.Enqueue(ctx, pool.Project, thread.ID, uuid.NewString(), conversation.Command{Kind: "prompt", Text: "pool followup"}); err != nil {
		t.Fatal(err)
	}
	prompts := make(chan string, 1)
	poolCtx, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan error, 1)
	go func() {
		done <- RunPool(poolCtx, PoolConfig{Store: local, Client: client, PoolID: pool.ID, PollInterval: 20 * time.Millisecond, HeartbeatInterval: time.Second, Open: func(ctx context.Context, current storage.WorkerRun, sink conversation.Sink) (providers.Session, error) {
			if current.NativeSessionID != "" || current.ConversationID != thread.ID {
				return nil, errors.New("pool opened wrong recovery")
			}
			if err := sink(ctx, conversation.Event{Kind: "session_ready", SessionID: "context-native"}); err != nil {
				return nil, err
			}
			return &contextPromptSession{waitingPresenceSession: waitingPresenceSession{done: make(chan struct{})}, prompts: prompts, sink: sink}, nil
		}})
	}()
	select {
	case prompt := <-prompts:
		if !strings.Contains(prompt, "pool retained context") {
			t.Fatalf("lost context: %s", prompt)
		}
	case err := <-done:
		t.Fatalf("pool stopped: %v", err)
	case <-ctx.Done():
		t.Fatal("pool did not discover recovery")
	}
	stop()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("pool did not stop")
	}
}

func TestOfflineStartupRecordsConnectBeforeDrainingOrdinaryOutbox(t *testing.T) {
	_, local, client, run, _ := lifecycleGatewayFixture(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/append") {
				http.Error(w, "gateway unavailable", http.StatusServiceUnavailable)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if _, err := local.QueueWorkerEvent(ctx, run.ID, conversation.Event{Kind: "state", Status: "worker_stopped", Text: "earlier event"}); err != nil {
		t.Fatal(err)
	}
	workerCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- Run(workerCtx, Config{Store: local, Client: client, RunID: run.ID}) }()
	waitLifecycle(t, ctx, func() bool {
		entries, err := local.WorkerOutbox(ctx, run.ID, 100)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if entry.Kind != "event" {
				continue
			}
			var event conversation.Event
			if json.Unmarshal(entry.Payload, &event) == nil && event.Status == "worker_starting" && strings.Contains(string(event.Data), `"phase":"connect"`) {
				return true
			}
		}
		return false
	})
	stop()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("worker did not stop")
	}
}
