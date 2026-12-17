package worker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/google/uuid"
	server "github.com/nitecon/amux/gateway"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/providers"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/conversation"
	"github.com/nitecon/amux/worker/identity/agent"
)

func lifecycleGatewayFixture(t *testing.T, intercept func(http.Handler) http.Handler) (*storage.Store, *storage.Store, *gatewayclient.Client, storage.WorkerRun, *storage.Conversation) {
	return lifecycleGatewayProviderFixture(t, intercept, "codex")
}

func lifecycleGatewayProviderFixture(t *testing.T, intercept func(http.Handler) http.Handler, provider string) (*storage.Store, *storage.Store, *gatewayclient.Client, storage.WorkerRun, *storage.Conversation) {
	t.Helper()
	ctx := t.Context()
	remote, err := openWorkerFixture(ctx, filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { remote.Close() })
	if err := remote.InsertProject(ctx, storage.Project{Ident: "demo", ChannelName: "demo", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	task, err := remote.InsertTask(ctx, storage.TaskInsert{Project: "demo", Title: "Reconnect", Reporter: "user"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	owner := agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: provider, OS: "linux"}
	thread, err := remote.CreateConversation(ctx, "demo", task.ID, &owner)
	if err != nil {
		t.Fatal(err)
	}
	gateway, err := server.NewHandler(remote, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	var handler http.Handler = gateway
	if intercept != nil {
		handler = intercept(handler)
	}
	host := httptest.NewServer(handler)
	t.Cleanup(func() { host.Close() })
	t.Cleanup(func() {
		gateway.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	})
	client, err := gatewayclient.New(host.URL, "fixture", nil)
	if err != nil {
		t.Fatal(err)
	}
	local, err := openWorkerFixture(ctx, filepath.Join(t.TempDir(), "worker.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { local.Close() })
	run := storage.WorkerRun{ID: uuid.NewString(), Server: client.Endpoint(), Project: "demo", ConversationID: thread.ID, Directory: t.TempDir(), Owner: owner}
	if err := local.SaveWorkerRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	return remote, local, client, run, thread
}

func waitLifecycle(t *testing.T, ctx context.Context, read func() bool) {
	t.Helper()
	for !read() {
		select {
		case <-ctx.Done():
			t.Fatal("timed out waiting for lifecycle event")
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func countLifecycle(events []storage.ConversationEvent, phase, status string) int {
	count := 0
	for _, e := range events {
		if e.Event.Status == status && strings.Contains(string(e.Event.Data), `"phase":"`+phase+`"`) {
			count++
		}
	}
	return count
}

func TestWorkerLifecycleKeepsBackgroundFailureWhenParentStops(t *testing.T) {
	var reject atomic.Bool
	allowFailure := make(chan struct{})
	_, local, client, run, thread := lifecycleGatewayFixture(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/append") && reject.CompareAndSwap(true, false) {
				select {
				case <-allowFailure:
				case <-r.Context().Done():
					return
				}
				http.Error(w, "denied", http.StatusForbidden)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	parent, stop := context.WithCancel(ctx)
	defer stop()
	config := Config{Store: local, Client: client, RunID: run.ID}
	config.Open = func(openCtx context.Context, _ storage.WorkerRun, _ conversation.Sink) (providers.Session, error) {
		reject.Store(true)
		err := recordLifecycle(openCtx, config, "provider_start", "worker_starting", nil)
		close(allowFailure)
		if err != nil {
			return nil, err
		}
		<-openCtx.Done()
		// The background failure has already canceled the child. A later user
		// stop must not replace that original cause with generic cancellation.
		stop()
		return nil, openCtx.Err()
	}
	err := Run(parent, config)
	var response *gatewayclient.HTTPError
	if !errors.As(err, &response) || response.Status != http.StatusForbidden {
		t.Fatalf("background failure lost after parent stop: %v", err)
	}
	events, err := client.ConversationEvents(ctx, run.Project, thread.ID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range events {
		if event.Event.Status == "worker_failed" && strings.Contains(event.Event.Text, "HTTP 403") {
			return
		}
	}
	t.Fatalf("gateway did not retain the original failure: %+v", events)
}

func TestWorkerLifecycleAppendOutageAndRecovery(t *testing.T) {
	var online atomic.Bool
	remote, local, client, run, thread := lifecycleGatewayFixture(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/append") && !online.Load() {
				http.Error(w, "offline", http.StatusServiceUnavailable)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	config := Config{Store: local, Client: client, RunID: run.ID}
	if err := recordLifecycle(ctx, config, "connect", "worker_starting", nil); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- flushWithLifecycle(ctx, config) }()
	waitLifecycle(t, ctx, func() bool {
		entries, err := local.WorkerOutbox(ctx, run.ID, 100)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if strings.Contains(string(entry.Payload), `"worker_disconnected"`) {
				return true
			}
		}
		return false
	})
	if events, err := remote.ConversationEvents(ctx, "demo", thread.ID, 0, 100); err != nil || len(events) != 0 {
		t.Fatalf("offline gateway events: %+v %v", events, err)
	}
	online.Store(true)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	events, err := client.ConversationEvents(ctx, "demo", thread.ID, 0, 100)
	if err != nil || countLifecycle(events, "gateway_append", "worker_disconnected") != 1 || countLifecycle(events, "gateway_append", "worker_connected") != 1 {
		t.Fatalf("gateway reconnect events: %+v %v", events, err)
	}
	entries, err := local.WorkerOutbox(ctx, run.ID, 100)
	if err != nil || len(entries) != 0 {
		t.Fatalf("undrained outbox: %+v %v", entries, err)
	}
}

func TestWorkerLifecycleAppendRecoveryAfterInterruptedFlush(t *testing.T) {
	var online atomic.Bool
	_, local, client, run, thread := lifecycleGatewayFixture(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/append") && !online.Load() {
				http.Error(w, "offline", http.StatusServiceUnavailable)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	config := Config{Store: local, Client: client, RunID: run.ID}
	if err := recordLifecycle(ctx, config, "connect", "worker_starting", nil); err != nil {
		t.Fatal(err)
	}
	offlineCtx, interrupt := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- flushWithLifecycle(offlineCtx, config) }()
	waitLifecycle(t, ctx, func() bool {
		entries, err := local.WorkerOutbox(ctx, run.ID, 100)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if strings.Contains(string(entry.Payload), `"worker_disconnected"`) {
				return true
			}
		}
		return false
	})
	interrupt()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupted flush: %v", err)
	}
	online.Store(true)
	if err := flushWithLifecycle(ctx, config); err != nil {
		t.Fatal(err)
	}
	events, err := client.ConversationEvents(ctx, "demo", thread.ID, 0, 100)
	if err != nil || countLifecycle(events, "gateway_append", "worker_disconnected") != 1 || countLifecycle(events, "gateway_append", "worker_connected") != 1 {
		t.Fatalf("recovered events: %+v %v", events, err)
	}
	entries, err := local.WorkerOutbox(ctx, run.ID, 100)
	if err != nil || len(entries) != 0 {
		t.Fatalf("undrained outbox: %+v %v", entries, err)
	}
}

func TestWorkerLifecycleStreamDisconnectAndRecovery(t *testing.T) {
	var online atomic.Bool
	var first atomic.Bool
	var remote *storage.Store
	var thread *storage.Conversation
	var local *storage.Store
	var client *gatewayclient.Client
	var run storage.WorkerRun
	remote, local, client, run, thread = lifecycleGatewayFixture(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/stream") && !online.Load() {
				if !first.CompareAndSwap(false, true) {
					http.Error(w, "offline", http.StatusServiceUnavailable)
					return
				}
				current, err := remote.Conversation(r.Context(), "demo", thread.ID)
				if err != nil {
					http.Error(w, "conversation unavailable", http.StatusInternalServerError)
					return
				}
				conn, err := websocket.Accept(w, r, nil)
				if err != nil {
					return
				}
				defer conn.CloseNow()
				if err := wsjson.Write(r.Context(), conn, map[string]any{"type": "ready", "version": 1, "conversation_id": thread.ID, "generation": current.Generation, "owner": current.Owner}); err != nil {
					return
				}
				_ = conn.Close(websocket.StatusGoingAway, "injected outage")
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	workerCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	open := func(ctx context.Context, _ storage.WorkerRun, sink conversation.Sink) (providers.Session, error) {
		if err := sink(ctx, conversation.Event{Kind: "session_ready", SessionID: "native"}); err != nil {
			return nil, err
		}
		return &poolFixtureSession{done: make(chan struct{}), sink: sink, started: make(chan string, 1), release: make(chan struct{})}, nil
	}
	go func() { done <- Run(workerCtx, Config{Store: local, Client: client, RunID: run.ID, Open: open}) }()
	defer func() {
		stop()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("worker did not stop")
		}
	}()
	waitEvents := func(connected, disconnected int) {
		waitLifecycle(t, ctx, func() bool {
			events, err := client.ConversationEvents(ctx, "demo", thread.ID, 0, 100)
			if err != nil {
				t.Fatal(err)
			}
			return countLifecycle(events, "gateway_stream", "worker_connected") >= connected && countLifecycle(events, "gateway_stream", "worker_disconnected") >= disconnected
		})
	}
	waitEvents(1, 1)
	online.Store(true)
	waitEvents(2, 1)
	events, err := client.ConversationEvents(ctx, "demo", thread.ID, 0, 100)
	if err != nil || countLifecycle(events, "gateway_stream", "worker_disconnected") != 1 || countLifecycle(events, "gateway_stream", "worker_connected") != 2 {
		t.Fatalf("stream events: %+v %v", events, err)
	}
	current, err := client.Conversation(ctx, "demo", thread.ID)
	if err != nil || current.TaskID != thread.TaskID {
		t.Fatalf("task binding: %+v %v", current, err)
	}
	detail, err := remote.Task(ctx, "demo", thread.TaskID)
	if err != nil || detail.Task.Status == "done" {
		t.Fatalf("task status: %+v %v", detail, err)
	}
}

func TestWorkerLifecycleProviderFixture(t *testing.T) {
	if os.Getenv("AMUX_LIFECYCLE_STDERR_FIXTURE") != "1" {
		return
	}
	fmt.Fprint(os.Stderr, strings.Repeat("startup noise\n", 12_000))
	fmt.Fprintln(os.Stderr, "worker lifecycle fixture startup stderr")
	os.Exit(7)
}

type loseAppendReceiptTransport struct {
	dropped atomic.Bool
}

func (t *loseAppendReceiptTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	response, err := http.DefaultTransport.RoundTrip(r)
	if err == nil && response.StatusCode == http.StatusSwitchingProtocols && strings.HasSuffix(r.URL.Path, "/append") {
		if body, ok := response.Body.(io.ReadWriteCloser); ok {
			response.Body = &loseAppendReceiptBody{ReadWriteCloser: body, dropped: &t.dropped}
		}
	}
	return response, err
}

type loseAppendReceiptBody struct {
	io.ReadWriteCloser
	dropped *atomic.Bool
}

func (b *loseAppendReceiptBody) Read(p []byte) (int, error) {
	n, err := b.ReadWriteCloser.Read(p)
	if n > 0 && b.dropped.CompareAndSwap(false, true) {
		_ = b.Close()
		return 0, errors.New("injected lost websocket receipt")
	}
	return n, err
}

func TestWorkerLifecycleStartupFailuresReachGateway(t *testing.T) {
	for _, stage := range []string{"checkout", "preload", "provider_start", "partial_provider_start", "native_codex", "native_claude"} {
		t.Run(stage, func(t *testing.T) {
			ctx := t.Context()
			remote, err := openWorkerFixture(ctx, filepath.Join(t.TempDir(), "gateway.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer remote.Close()
			if err := remote.InsertProject(ctx, storage.Project{Ident: "demo", ChannelName: "demo", Kind: "adhoc"}); err != nil {
				t.Fatal(err)
			}
			task, err := remote.InsertTask(ctx, storage.TaskInsert{Project: "demo", Title: "Startup", Reporter: "user"}, nil)
			if err != nil {
				t.Fatal(err)
			}
			owner := agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "codex", OS: "linux"}
			if stage == "native_claude" {
				owner.Provider = "claude"
			}
			thread, err := remote.CreateConversation(ctx, "demo", task.ID, &owner)
			if err != nil {
				t.Fatal(err)
			}
			gateway, err := server.NewHandler(remote, "fixture")
			if err != nil {
				t.Fatal(err)
			}
			defer gateway.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
			var reads atomic.Int32
			host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && r.URL.Path == "/v1/projects/demo/conversations/"+thread.ID {
					n := reads.Add(1)
					if (stage == "checkout" && n == 1) || (stage == "preload" && n == 2) {
						http.Error(w, "injected failure", http.StatusBadRequest)
						return
					}
				}
				gateway.ServeHTTP(w, r)
			}))
			defer host.Close()
			client, err := gatewayclient.New(host.URL, "fixture", nil)
			if err != nil {
				t.Fatal(err)
			}
			local, err := openWorkerFixture(ctx, filepath.Join(t.TempDir(), "worker.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer local.Close()
			run := storage.WorkerRun{ID: uuid.NewString(), Server: client.Endpoint(), Project: "demo", ConversationID: thread.ID, Directory: t.TempDir(), Owner: owner}
			if strings.HasPrefix(stage, "native_") {
				t.Setenv("AMUX_LIFECYCLE_STDERR_FIXTURE", "1")
				executable, err := os.Executable()
				if err != nil {
					t.Fatal(err)
				}
				run.Command = []string{executable, "-test.run=^TestWorkerLifecycleProviderFixture$", "--"}
			}
			if err := local.SaveWorkerRun(ctx, run); err != nil {
				t.Fatal(err)
			}
			injected := errors.New("injected provider start failure")
			open := func(ctx context.Context, _ storage.WorkerRun, sink conversation.Sink) (providers.Session, error) {
				if stage == "partial_provider_start" {
					if err := sink(ctx, conversation.Event{Kind: "session_ready", SessionID: "native"}); err != nil {
						return nil, err
					}
					if err := sink(ctx, conversation.Event{Kind: "text_delta", SessionID: "native", Text: "partial startup output"}); err != nil {
						return nil, err
					}
				}
				return nil, injected
			}
			if strings.HasPrefix(stage, "native_") {
				open = OpenNative
			}
			if err := Run(ctx, Config{Store: local, Client: client, RunID: run.ID, Open: open}); err == nil {
				t.Fatal("expected startup error")
			}
			events, err := client.ConversationEvents(ctx, "demo", thread.ID, 0, 100)
			if err != nil {
				t.Fatal(err)
			}
			wantPhase := stage
			if stage == "partial_provider_start" || strings.HasPrefix(stage, "native_") {
				wantPhase = "provider_start"
			}
			failure, partial, diagnostic := false, false, false
			for _, entry := range events {
				if entry.Event.Status == "worker_failed" && strings.Contains(string(entry.Event.Data), `"phase":"`+wantPhase+`"`) {
					failure = true
					diagnostic = strings.Contains(entry.Event.Text, "worker lifecycle fixture startup stderr") && entry.Event.SessionID == "" && len(entry.Event.Text) <= 64<<10
				}
				if entry.Event.Text == "partial startup output" {
					partial = true
				}
			}
			if !failure || (stage == "partial_provider_start" && !partial) {
				t.Fatalf("missing diagnostics: %+v", events)
			}
			if strings.HasPrefix(stage, "native_") && !diagnostic {
				t.Fatalf("native stderr diagnostic missing: %+v", events)
			}
			if stage == "provider_start" {
				stop := errors.New("failure received")
				streamCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
				defer cancel()
				var received *storage.ConversationEvent
				err := client.Stream(streamCtx, "demo", thread.ID, gatewayclient.Cursor{Generation: thread.Generation}, func(frame gatewayclient.Frame) error {
					if frame.Event != nil && frame.Event.Event.Status == "worker_failed" {
						received = frame.Event
						return stop
					}
					return nil
				})
				if !errors.Is(err, stop) || received == nil || received.ConversationID != thread.ID || received.Event.SessionID != "" {
					t.Fatalf("websocket replay: %+v %v", received, err)
				}
				bound, err := client.Conversation(ctx, "demo", thread.ID)
				if err != nil || bound.TaskID != task.ID || bound.NativeSessionID != "" {
					t.Fatalf("conversation binding: %+v %v", bound, err)
				}
			}
			pending, err := local.WorkerOutbox(ctx, run.ID, 100)
			if err != nil || len(pending) != 0 {
				t.Fatalf("undrained outbox: %+v %v", pending, err)
			}
		})
	}
}

func TestWorkerLifecyclePendingTakeoverReplaysAfterLostAcknowledgement(t *testing.T) {
	ctx := t.Context()
	remote, err := openWorkerFixture(ctx, filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer remote.Close()
	if err := remote.InsertProject(ctx, storage.Project{Ident: "demo", ChannelName: "demo", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	task, err := remote.InsertTask(ctx, storage.TaskInsert{Project: "demo", Title: "Pending takeover", Reporter: "user"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	owner := agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "codex", OS: "linux"}
	thread, err := remote.CreateConversation(ctx, "demo", task.ID, &owner)
	if err != nil {
		t.Fatal(err)
	}
	gateway, err := server.NewHandler(remote, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	defer gateway.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	host := httptest.NewServer(gateway)
	defer host.Close()
	client, err := gatewayclient.New(host.URL, "fixture", nil)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "worker.db")
	local, err := storage.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	run := storage.WorkerRun{ID: uuid.NewString(), Server: client.Endpoint(), Project: "demo", ConversationID: thread.ID, Directory: t.TempDir(), Owner: owner}
	if err := local.SaveWorkerRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	planned, err := local.PrepareWorkerInstance(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	pending := owner
	pending.InstanceID = planned.PendingInstanceID
	if err := client.Resume(ctx, *planned, pending); err != nil {
		t.Fatal(err)
	}
	config := Config{Store: local, Client: client, RunID: run.ID}
	if err := recordLifecycle(ctx, config, "claim", "worker_failed", errors.New("lost resume response")); err != nil {
		t.Fatal(err)
	}
	entries, err := local.WorkerOutbox(ctx, run.ID, 100)
	if err != nil || len(entries) != 1 {
		t.Fatalf("outbox: %+v %v", entries, err)
	}
	publication, err := lifecyclePublisher(ctx, config.Client, *planned, entries[0])
	if err != nil || publication.Owner != pending {
		t.Fatalf("publication owner: %+v %v", publication.Owner, err)
	}
	transport := &loseAppendReceiptTransport{}
	flaky, err := gatewayclient.New(host.URL, "fixture", &http.Client{Transport: transport})
	if err != nil {
		t.Fatal(err)
	}
	if err := Flush(ctx, local, flaky, run.ID); !errors.Is(err, gatewayclient.ErrUnavailable) || !transport.dropped.Load() {
		t.Fatalf("expected lost websocket receipt: %v, dropped=%v", err, transport.dropped.Load())
	}
	remaining, err := local.WorkerOutbox(ctx, run.ID, 100)
	if err != nil || len(remaining) != 1 || remaining[0].ID != entries[0].ID {
		t.Fatalf("lost receipt acknowledged locally: %+v %v", remaining, err)
	}
	committed, err := client.ConversationEvents(ctx, "demo", thread.ID, 0, 100)
	if err != nil || len(committed) != 1 || committed[0].ID != entries[0].ID {
		t.Fatalf("gateway commit: %+v %v", committed, err)
	}
	// Restart with the unacknowledged journal entry and replay the same UUID.
	if err := local.Close(); err != nil {
		t.Fatal(err)
	}
	local, err = storage.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer local.Close()
	if err := Flush(ctx, local, client, run.ID); err != nil {
		t.Fatal(err)
	}
	events, err := client.ConversationEvents(ctx, "demo", thread.ID, 0, 100)
	if err != nil || len(events) != 1 || events[0].ID != entries[0].ID {
		t.Fatalf("replay: %+v %v", events, err)
	}
	remaining, err = local.WorkerOutbox(ctx, run.ID, 100)
	if err != nil || len(remaining) != 0 {
		t.Fatalf("pending: %+v %v", remaining, err)
	}
}
