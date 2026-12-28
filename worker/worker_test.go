package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	server "github.com/nitecon/amux/gateway"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/providers"
	"github.com/nitecon/amux/providers/acp"
	"github.com/nitecon/amux/providers/claude"
	"github.com/nitecon/amux/providers/codex"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/testfixture"
	"github.com/nitecon/amux/worker/conversation"
	"github.com/nitecon/amux/worker/identity/agent"
)

var openWorkerFixture = testfixture.CloneDatabase(storage.Open)

type fixtureSession struct {
	done      chan struct{}
	closeOnce sync.Once
	sink      conversation.Sink
	entered   chan string
	resolved  chan struct{}
	fenceGate chan struct{}
	count     atomic.Int32
}

func (f *fixtureSession) Prompt(ctx context.Context, text string) (string, error) {
	f.count.Add(1)
	f.entered <- text
	if err := f.sink(ctx, conversation.Event{Kind: "permission", SessionID: "native", RequestID: `"permission-1"`, Options: []conversation.PermissionOption{{ID: "reject", Name: "Reject", Kind: "reject_once"}}}); err != nil {
		return "", err
	}
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-f.resolved:
	}
	if err := f.sink(ctx, conversation.Event{Kind: "turn_completed", SessionID: "native", Status: "end_turn"}); err != nil {
		return "", err
	}
	return "end_turn", nil
}
func (f *fixtureSession) ResolvePermission(ctx context.Context, id, option string) error {
	if id == `"permission-fence"` && option == "reject" && f.fenceGate != nil {
		close(f.fenceGate)
		<-ctx.Done()
		// Simulate successful provider completion racing cancellation so the
		// following foreground journal read sees the canceled run context.
		return nil
	}
	if id != `"permission-1"` || option != "reject" {
		return errors.New("unexpected permission")
	}
	f.resolved <- struct{}{}
	return nil
}
func (f *fixtureSession) Done() <-chan struct{} { return f.done }
func (f *fixtureSession) Err() error            { return nil }
func (f *fixtureSession) Close() error          { f.closeOnce.Do(func() { close(f.done) }); return nil }

type flakyTransport struct {
	base          http.RoundTripper
	offline       atomic.Bool
	loseClaim     atomic.Bool
	loseEvent     atomic.Bool
	holdLostClaim func(context.Context)
}

func (f *flakyTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if f.offline.Load() {
		return nil, errors.New("offline")
	}
	result, err := f.base.RoundTrip(r)
	if err == nil && r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/events") && f.loseEvent.CompareAndSwap(true, false) {
		result.Body.Close()
		return nil, errors.New("event acknowledgement lost")
	}
	if err == nil && strings.HasSuffix(r.URL.Path, "/claim") && f.loseClaim.CompareAndSwap(true, false) {
		result.Body.Close()
		if f.holdLostClaim != nil {
			f.holdLostClaim(r.Context())
		}
		return nil, errors.New("claim response lost")
	}
	return result, err
}
func TestWorkerKeepsOfflineOutputAndDoesNotRepeatLostClaim(t *testing.T) {
	setupStarted := time.Now()
	ctx := t.Context()
	remote, err := openWorkerFixture(ctx, filepath.Join(t.TempDir(), "remote.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer remote.Close()
	if err = remote.InsertProject(ctx, storage.Project{Ident: "demo", ChannelName: "demo", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	task, err := remote.InsertTask(ctx, storage.TaskInsert{Project: "demo", Title: "Remote task", Reporter: "user"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	owner := agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "antigravity", OS: "linux"}
	bound, err := remote.CreateConversation(ctx, "demo", task.ID, &owner)
	if err != nil {
		t.Fatal(err)
	}
	handler, err := server.NewHandler(remote, "secret")
	if err != nil {
		t.Fatal(err)
	}
	var current atomic.Value
	current.Store(handler)
	var recallCount atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/projects/demo/memories/search" {
			var request memory.RetrievalRequest
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Query != "Inspect the task" || request.Limit != 5 {
				t.Errorf("recall request: %+v, %v", request, err)
				http.Error(w, "invalid", http.StatusBadRequest)
				return
			}
			recallCount.Add(1)
			_ = json.NewEncoder(w).Encode(memory.RetrievalResponse{Results: []memory.RetrievalResult{{Memory: storage.GatewayMemory{ProjectIdent: "demo", Content: "fixture context"}}}})
			return
		}
		current.Load().(http.Handler).ServeHTTP(w, r)
	}))
	defer srv.Close()
	defer func() {
		current.Load().(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	}()
	claimCommitted, loseResponse := make(chan struct{}), make(chan struct{})
	transport := &flakyTransport{base: http.DefaultTransport, holdLostClaim: func(ctx context.Context) {
		close(claimCommitted)
		select {
		case <-loseResponse:
		case <-ctx.Done():
		}
	}}
	transport.loseClaim.Store(true)
	transport.loseEvent.Store(true)
	client, err := gatewayclient.New(srv.URL, "secret", &http.Client{Transport: transport})
	if err != nil {
		t.Fatal(err)
	}
	local, err := openWorkerFixture(ctx, filepath.Join(t.TempDir(), "worker.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer local.Close()
	run := storage.WorkerRun{ID: uuid.NewString(), Server: client.Endpoint(), Project: "demo", ConversationID: bound.ID, Directory: t.TempDir(), Owner: owner}
	if err = local.SaveWorkerRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	setupElapsed := time.Since(setupStarted)
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	executionStarted := time.Now()
	provider := &fixtureSession{done: make(chan struct{}), entered: make(chan string, 2), resolved: make(chan struct{}, 1), fenceGate: make(chan struct{})}
	workerCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	var once sync.Once
	open := func(ctx context.Context, r storage.WorkerRun, sink conversation.Sink) (providers.Session, error) {
		once.Do(func() { provider.sink = sink })
		if err := sink(ctx, conversation.Event{Kind: "session_ready", SessionID: "native"}); err != nil {
			return nil, err
		}
		return provider, nil
	}
	go func() {
		defer close(done)
		done <- Run(workerCtx, Config{Store: local, Client: client, RunID: run.ID, Open: open})
	}()
	defer func() {
		stop()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("worker did not stop")
		}
	}()
	promptID := uuid.NewString()
	if err = client.Enqueue(ctx, "demo", bound.ID, promptID, conversation.Command{Kind: "prompt", Text: "Inspect the task"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-claimCommitted:
	case err := <-done:
		t.Fatalf("worker exited before the reserved claim after setup %s and execution %s: %v", setupElapsed, time.Since(executionStarted), err)
	case <-ctx.Done():
		t.Fatalf("worker never sent the reserved claim after setup %s and execution %s: %v", setupElapsed, time.Since(executionStarted), ctx.Err())
	}
	canonical, err := remote.ConversationCommands(ctx, "demo", bound.ID, 0, 1)
	if err != nil || len(canonical) != 1 || canonical[0].ID != promptID || canonical[0].State != "claimed" {
		t.Fatalf("gateway did not commit the intercepted claim: %+v, %v", canonical, err)
	}
	active, err := local.WorkerRun(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := local.StageWorkerHandoff(ctx, active.ID, active.Owner, active.ThreadGeneration, uuid.NewString(), active.Directory, json.RawMessage(`{"target":"peer"}`)); !errors.Is(err, storage.ErrWorkerPromptClaimPending) {
		t.Fatalf("handoff overtook a committed prompt whose receipt was unavailable: %v", err)
	}
	close(loseResponse)
	select {
	case prompt := <-provider.entered:
		if !strings.HasPrefix(prompt, "Inspect the task\n\n") || !strings.Contains(prompt, "[bound project: demo] fixture context") || recallCount.Load() != 1 {
			t.Fatalf("provider prompt %q, recall calls %d", prompt, recallCount.Load())
		}
	case err := <-done:
		t.Fatalf("worker exited: %v", err)
	case <-ctx.Done():
		t.Fatal("worker never entered provider")
	}
	var permission storage.ConversationEvent
	for permission.ID == "" {
		changed := remote.ConversationChanges()
		taskChats, err := client.TaskConversations(ctx, "demo", task.ID, "", 10)
		if err != nil || len(taskChats) != 1 || taskChats[0].ID != bound.ID || taskChats[0].TaskID != task.ID {
			t.Fatalf("task history lost the execution conversation: %+v, %v", taskChats, err)
		}
		events, err := remote.ConversationEvents(ctx, "demo", taskChats[0].ID, 0, 100)
		if err != nil {
			t.Fatal(err)
		}
		for _, event := range events {
			if event.Event.Kind == "permission" {
				permission = event
			}
		}
		if permission.ID == "" {
			select {
			case <-changed:
			case <-ctx.Done():
				t.Fatal("permission was not published")
			}
		}
	}
	transport.offline.Store(true)
	if err := handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(ctx); err != nil {
		t.Fatal(err)
	}
	// Provider output continues without an HTTP connection or a UI.
	if err = provider.sink(ctx, conversation.Event{Kind: "text_delta", SessionID: "native", Text: "recorded while offline"}); err != nil {
		t.Fatal(err)
	}
	outbox, err := local.WorkerOutbox(ctx, run.ID, 100)
	if err != nil || len(outbox) == 0 {
		t.Fatalf("offline output not durable: %+v %v", outbox, err)
	}
	replacement, err := server.NewHandler(remote, "secret")
	if err != nil {
		t.Fatal(err)
	}
	current.Store(replacement)
	transport.offline.Store(false)
	if err = client.Enqueue(ctx, "demo", bound.ID, uuid.NewString(), conversation.Command{Kind: "permission", PermissionEventID: permission.ID, OptionID: "reject"}); err != nil {
		t.Fatal(err)
	}
	finished := false
	for !finished {
		changed := remote.ConversationChanges()
		commands, err := remote.ConversationCommands(ctx, "demo", bound.ID, 0, 100)
		if err != nil {
			t.Fatal(err)
		}
		finished = true
		for _, command := range commands {
			if command.State != "done" {
				finished = false
			}
		}
		if !finished {
			select {
			case <-changed:
			case err := <-done:
				t.Fatalf("worker exited before completion: %v", err)
			case <-ctx.Done():
				t.Fatal("worker did not reconnect")
			}
		}
	}
	if provider.count.Load() != 1 {
		t.Fatalf("prompt executed %d times", provider.count.Load())
	}
	events, err := remote.ConversationEvents(ctx, "demo", bound.ID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	readyEvents := 0
	userMessages := 0
	for _, event := range events {
		if event.Event.Kind == "session_ready" {
			readyEvents++
		}
		if event.Event.Text == "recorded while offline" {
			found = true
		}
		if event.Event.Kind == "user_message" {
			userMessages++
			if event.Event.Text != "Inspect the task" {
				t.Fatalf("durable user message changed: %q", event.Event.Text)
			}
		}
	}
	if readyEvents != 1 {
		t.Fatalf("lost acknowledgement duplicated session event: %d", readyEvents)
	}
	if !found {
		t.Fatal("offline output disappeared on reconnect")
	}
	if userMessages != 1 || recallCount.Load() != 1 {
		t.Fatalf("user messages %d, recall calls %d", userMessages, recallCount.Load())
	}
	// Hold the foreground in provider I/O until the background owner fence
	// cancels its context. The ensuing journal read must not hide that fence.
	if err := provider.sink(ctx, conversation.Event{Kind: "permission", SessionID: "native", RequestID: `"permission-fence"`, Options: []conversation.PermissionOption{{ID: "reject", Name: "Reject", Kind: "reject_once"}}}); err != nil {
		t.Fatal(err)
	}
	var fencePermission string
	for fencePermission == "" {
		changed := remote.ConversationChanges()
		events, err := remote.ConversationEvents(ctx, "demo", bound.ID, 0, 100)
		if err != nil {
			t.Fatal(err)
		}
		for _, event := range events {
			if event.Event.Kind == "permission" && event.Event.RequestID == `"permission-fence"` {
				fencePermission = event.ID
			}
		}
		if fencePermission == "" {
			select {
			case <-changed:
			case err := <-done:
				t.Fatalf("worker exited: %v", err)
			case <-ctx.Done():
				t.Fatal("fence permission was not published")
			}
		}
	}
	if err := client.Enqueue(ctx, "demo", bound.ID, uuid.NewString(), conversation.Command{Kind: "permission", PermissionEventID: fencePermission, OptionID: "reject"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-provider.fenceGate:
	case err := <-done:
		t.Fatalf("worker exited before foreground gate: %v", err)
	case <-ctx.Done():
		t.Fatal("foreground gate not entered")
	}
	currentOwner, err := remote.Conversation(ctx, "demo", bound.ID)
	if err != nil {
		t.Fatal(err)
	}
	replacementOwner := currentOwner.Owner
	replacementOwner.InstanceID = uuid.NewString()
	if _, err = remote.ResumeConversation(ctx, "demo", bound.ID, currentOwner.Owner.InstanceID, &replacementOwner); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		var response *gatewayclient.HTTPError
		if !errors.As(err, &response) || response.Status != 409 {
			t.Fatalf("worker did not stop on owner fence: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("stale worker continued after ownership change")
	}

}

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

func TestMissingNativeSession(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "claude session", err: fmt.Errorf("initialize Claude stream protocol: %w: id", claude.ErrMissingSession), want: true},
		{name: "codex thread", err: errors.Join(codex.ErrMissingThread, errors.New("no rollout found")), want: true},
		{name: "other failure", err: errors.New("provider exited"), want: false},
		{name: "no failure", err: nil, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := MissingNativeSession(tt.err); got != tt.want {
				t.Errorf("MissingNativeSession(%v)\n Recv: %#v\n Want %#v", tt.err, got, tt.want)
			}
		})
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
	ctx, cancel := context.WithTimeout(t.Context(), poolFixtureWait)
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

// Provider Start functions return concrete pointers. Converting a nil pointer
// and startup error to Session must not make worker cleanup call its methods.
func TestRunDoesNotOwnFailedProviderSession(t *testing.T) {
	for _, provider := range []string{"antigravity", "codex", "claude"} {
		t.Run(provider, func(t *testing.T) {
			ctx := context.Background()
			remote, err := openWorkerFixture(ctx, filepath.Join(t.TempDir(), "remote.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer remote.Close()
			if err := remote.InsertProject(ctx, storage.Project{Ident: "demo", ChannelName: "demo", Kind: "adhoc"}); err != nil {
				t.Fatal(err)
			}
			task, err := remote.InsertTask(ctx, storage.TaskInsert{Project: "demo", Title: "Startup failure", Reporter: "user"}, nil)
			if err != nil {
				t.Fatal(err)
			}
			actor := agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: provider, OS: "linux"}
			bound, err := remote.CreateConversation(ctx, "demo", task.ID, &actor)
			if err != nil {
				t.Fatal(err)
			}
			handler, err := server.NewHandler(remote, "fixture")
			if err != nil {
				t.Fatal(err)
			}
			host := httptest.NewServer(handler)
			defer host.Close()
			client, err := gatewayclient.New(host.URL, "fixture", nil)
			if err != nil {
				t.Fatal(err)
			}
			local, err := openWorkerFixture(ctx, filepath.Join(t.TempDir(), "local.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer local.Close()
			run := storage.WorkerRun{ID: uuid.NewString(), Server: client.Endpoint(), Project: "demo", ConversationID: bound.ID, Directory: t.TempDir(), Owner: actor}
			if err := local.SaveWorkerRun(ctx, run); err != nil {
				t.Fatal(err)
			}
			startupErr := errors.New("provider startup failed")
			opener := func(context.Context, storage.WorkerRun, conversation.Sink) (providers.Session, error) {
				switch provider {
				case "antigravity":
					var session *acp.Session
					return session, startupErr
				case "codex":
					var session *codex.Session
					return session, startupErr
				default:
					var session *claude.Session
					return session, startupErr
				}
			}
			if err := Run(ctx, Config{Store: local, Client: client, RunID: run.ID, Open: opener}); !errors.Is(err, startupErr) {
				t.Fatalf("startup error replaced: %v", err)
			}
			release, err := local.AcquireWorkerRun(run.ID)
			if err != nil {
				t.Fatalf("failed start retained run lease: %v", err)
			}
			release()
		})
	}
}
