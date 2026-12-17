package worker

import (
	"context"
	"encoding/json"
	"errors"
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
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/conversation"
	"github.com/nitecon/amux/worker/identity/agent"
)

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
	remote, err := storage.Open(ctx, filepath.Join(t.TempDir(), "remote.db"))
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
	local, err := storage.Open(ctx, filepath.Join(t.TempDir(), "worker.db"))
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
