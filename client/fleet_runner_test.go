package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/google/uuid"
	"github.com/nitecon/amux/auth"
	"github.com/nitecon/amux/auth/authn"
	server "github.com/nitecon/amux/gateway"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/identity/user"
	"github.com/nitecon/amux/providers"
	"github.com/nitecon/amux/providers/claude"
	"github.com/nitecon/amux/providers/codex"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/testfixture"
	"github.com/nitecon/amux/worker/conversation"
	"github.com/nitecon/amux/worker/identity/agent"
)

var openClientFixture = testfixture.CloneDatabase(storage.Open)

func TestFleetRetryBackoff(t *testing.T) {
	var retry fleetRetry
	now := time.Now()
	for _, want := range []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 15 * time.Minute, 15 * time.Minute} {
		retry.failed(now)
		if retry.delay != want || !retry.next.Equal(now.Add(want)) {
			t.Fatalf("retry = %+v, want delay %s", retry, want)
		}
		now = retry.next
	}
}

func TestFleetRetryFinished(t *testing.T) {
	now := time.Now()
	for _, test := range []struct {
		name     string
		delay    time.Duration
		duration time.Duration
		err      error
		want     time.Duration
	}{
		{"clean first run", 0, time.Second, nil, 0},
		{"clean stop clears failures", 8 * time.Minute, time.Second, nil, 0},
		{"short failure escalates", 2 * time.Minute, time.Second, errors.New("crash"), 4 * time.Minute},
		{"delay boundary escalates", 2 * time.Minute, 2 * time.Minute, errors.New("crash"), 4 * time.Minute},
		{"healthy run resets", 2 * time.Minute, 2*time.Minute + time.Second, errors.New("crash"), time.Minute},
		{"healthy run resets cap", 15 * time.Minute, 24 * time.Hour, errors.New("crash"), time.Minute},
	} {
		t.Run(test.name, func(t *testing.T) {
			retry := fleetRetry{delay: test.delay, next: now.Add(test.delay)}
			retry.finished(now.Add(-test.duration), now, test.err)
			if retry.delay != test.want {
				t.Fatalf("delay = %s, want %s", retry.delay, test.want)
			}
			if test.err == nil {
				if !retry.next.IsZero() {
					t.Fatalf("clean exit left retry deadline %s", retry.next)
				}
			} else if !retry.next.Equal(now.Add(test.want)) {
				t.Fatalf("retry deadline = %s, want %s", retry.next, now.Add(test.want))
			}
		})
	}
}

type fleetFixture struct {
	remote, local *storage.Store
	client        *gatewayclient.Client
	snapshots     chan []storage.FleetConversation
	failovers     chan string
	directory     string
	chat          *storage.Conversation
	pool          string
	principal     string
}

// report publishes live native presence for an agent, as a worker pool does
// for its chat agent ("<pool>/chat").
func (f fleetFixture) report(t *testing.T, ctx context.Context, source, principal string, origin agent.Origin) {
	t.Helper()
	host := source + "-host"
	report := storage.PresenceReport{Source: source, Sequence: 1, Hostname: &host, Agents: []storage.PresenceAgent{{ProjectIdent: "demo", Origin: origin}}}
	if accepted, err := f.remote.ReportPresenceWithPrincipal(ctx, report, time.Now(), principal); err != nil || !accepted {
		t.Fatalf("presence accepted %v, %v", accepted, err)
	}
}

func newFleetFixture(t *testing.T, ctx context.Context) fleetFixture {
	t.Helper()
	openStore := func() *storage.Store {
		s, err := openClientFixture(ctx, filepath.Join(t.TempDir(), "state.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		return s
	}
	remote, local := openStore(), openStore()
	if err := remote.InsertProject(ctx, storage.Project{Ident: "demo", ChannelName: "demo", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	handler, err := server.NewHandler(remote, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	// Fleet conversations only accept writes from the enrolled node that owns
	// them; a signed member session gives the fixture client such a principal.
	member, err := remote.CreateUser(ctx, "node", "", user.RoleMember, "unused")
	if err != nil {
		t.Fatal(err)
	}
	principal := "ui-user:" + strconv.FormatInt(member.ID, 10)
	session := authn.MintBrowserSession("fixture", *member, time.Now().Add(time.Hour).UnixMilli())
	snapshots := make(chan []storage.FleetConversation)
	failovers := make(chan string, 10)
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/restart-provider") {
			// The fixture client is bearer-only; fail over as the owning node.
			failovers <- r.URL.Path
			var expect storage.FleetProviderExpectation
			if err := json.NewDecoder(r.Body).Decode(&expect); err != nil || expect.SessionID == "" || expect.InstanceID == "" || expect.NativeSessionID == "" {
				http.Error(w, "failover without expectation", http.StatusBadRequest)
				return
			}
			err := remote.RestartFleetProviderThread(r.Context(), "demo", path.Base(path.Dir(r.URL.Path)), principal, expect)
			if err != nil {
				http.Error(w, err.Error(), http.StatusConflict)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.URL.Path != "/v1/fleet/conversations/stream" {
			r.Header.Del("Authorization")
			r.Header.Set("X-Gateway-UI", "1")
			r.Header.Set("Cookie", "gw_session="+session)
			handler.ServeHTTP(w, r)
			return
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		stream := conn.CloseRead(r.Context())
		for {
			select {
			case <-stream.Done():
				return
			case chats := <-snapshots:
				if err := wsjson.Write(stream, conn, map[string]any{"version": 1, "chats": chats}); err != nil {
					return
				}
			}
		}
	}))
	t.Cleanup(host.Close)
	client, err := gatewayclient.New(host.URL, "fixture", nil)
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	platform := runtime.GOOS
	if platform == "darwin" {
		platform = "macos"
	}
	pool, err := local.CreateWorkerPool(ctx, storage.WorkerPool{ID: uuid.NewString(), Server: client.Endpoint(), Project: "demo", Directory: directory, Provider: "codex", OS: platform})
	if err != nil {
		t.Fatal(err)
	}
	// Chats run on the pool's saved chat session, never on a task slot.
	saved, err := local.NextWorkerPoolChatReport(ctx, pool.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	f := fleetFixture{principal: principal, remote: remote, local: local, client: client, snapshots: snapshots, failovers: failovers, directory: directory, pool: pool.ID}
	f.report(t, ctx, pool.ID+"/chat", principal, saved.Owner)
	slot := 0
	target, err := remote.RegisterTarget(auth.WithEnrolledMachine(ctx, principal), "demo", storage.TargetRegistration{
		Slot: &slot, Chat: true, Origin: saved.Owner, Generation: saved.Owner.InstanceID,
	}, time.Now())
	if err != nil || target.Agent == nil {
		t.Fatalf("register fleet agent: %+v %v", target, err)
	}
	chat, err := remote.OpenFleetConversation(ctx, "demo", target.Agent.ID, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	f.chat = &chat.Conversation
	return f
}

func TestFleetMissingProviderThreadRestartsSameAgent(t *testing.T) {
	tests := []struct {
		name string
		err  error
	}{
		{name: "codex rollout text", err: errors.New("provider RPC error -32600: no rollout found for thread id missing-rollout")},
		{name: "codex missing thread", err: fmt.Errorf("open: %w", codex.ErrMissingThread)},
		{name: "claude missing session", err: fmt.Errorf("initialize Claude stream protocol: %w: missing-rollout", claude.ErrMissingSession)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testFleetMissingProviderThread(t, tt.err)
		})
	}
}

func testFleetMissingProviderThread(t *testing.T, missing error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	f := newFleetFixture(t, ctx)
	chat := *f.chat
	if err := f.local.SaveWorkerRun(ctx, storage.WorkerRun{
		ID: chat.ID, ConversationID: chat.ID, Project: "demo", Server: f.client.Endpoint(), Directory: f.directory, Owner: chat.Owner,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.local.QueueWorkerEvent(ctx, chat.ID, conversation.Event{Kind: "session_ready", SessionID: "missing-rollout"}); err != nil {
		t.Fatal(err)
	}
	started := make(chan storage.WorkerRun, 3)
	release := make(chan struct{})
	close(release)
	open := func(_ context.Context, run storage.WorkerRun, _ conversation.Sink) (providers.Session, error) {
		started <- run
		if run.NativeSessionID == "missing-rollout" {
			return nil, missing
		}
		return &blockingCloseSession{done: make(chan struct{}), release: release}, nil
	}
	complete := make(chan struct{})
	go func() {
		defer close(complete)
		runFleetConversations(ctx, f.local, f.client, open, nil, func(string, string) string { return f.directory }, nil, io.Discard)
	}()
	defer func() { cancel(); <-complete }()
	select {
	case f.snapshots <- []storage.FleetConversation{{Conversation: chat}}:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	waitRun := func() storage.WorkerRun {
		t.Helper()
		select {
		case run := <-started:
			return run
		case <-ctx.Done():
			t.Fatal("fleet provider did not start")
			return storage.WorkerRun{}
		}
	}
	if initial := waitRun(); initial.NativeSessionID != "missing-rollout" {
		t.Fatalf("test did not start previous provider thread: %+v", initial)
	}
	if next := waitRun(); next.NativeSessionID != "" || next.ConversationID != chat.ID || next.Owner.SessionID != chat.Owner.SessionID {
		t.Fatalf("provider restart changed agent identity: %+v", next)
	}
	events, err := f.remote.ConversationEvents(ctx, "demo", chat.ID, 0, 100)
	if err != nil || len(events) == 0 || events[0].Event.SessionID != "missing-rollout" {
		t.Fatalf("provider restart lost server history: %+v %v", events, err)
	}
	notices := 0
	for _, entry := range events {
		if entry.Event.Kind == "local_error" && strings.Contains(entry.Event.Text, "continues in a new session") {
			notices++
		}
	}
	if notices != 1 {
		t.Errorf("new session notices\n Recv: %#v\n Want %#v", notices, 1)
	}
	if got := len(f.failovers); got != 1 {
		t.Errorf("provider restarts\n Recv: %#v\n Want %#v", got, 1)
	}
}

type blockingCloseSession struct {
	done    chan struct{}
	release <-chan struct{}
}

func (s *blockingCloseSession) Done() <-chan struct{}                          { return s.done }
func (s *blockingCloseSession) Err() error                                     { return nil }
func (s *blockingCloseSession) Prompt(context.Context, string) (string, error) { return "", nil }
func (s *blockingCloseSession) ResolvePermission(context.Context, string, string) error {
	return nil
}
func (s *blockingCloseSession) Close() error { <-s.release; return nil }

func TestFleetRestartsConversationDesiredAgainDuringStop(t *testing.T) {
	tests := []struct {
		name          string
		duringStartup bool
	}{
		{name: "running", duringStartup: false},
		{name: "starting", duringStartup: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			testFleetRestartDuringStop(t, tt.duringStartup)
		})
	}
}

func testFleetRestartDuringStop(t *testing.T, duringStartup bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	fixture := newFleetFixture(t, ctx)
	starts := make(chan struct{}, 10)
	release := make(chan struct{})
	open := func(ctx context.Context, _ storage.WorkerRun, _ conversation.Sink) (providers.Session, error) {
		starts <- struct{}{}
		if duringStartup {
			<-ctx.Done()
			<-release
			return nil, ctx.Err()
		}
		return &blockingCloseSession{done: make(chan struct{}), release: release}, nil
	}
	// Every reconcile resolves the pool checkout once.
	reconciled := make(chan struct{}, 100)
	checkout := func(string, string) string {
		reconciled <- struct{}{}
		return fixture.directory
	}
	done := make(chan struct{})
	var stderr bytes.Buffer
	go func() {
		defer close(done)
		runFleetConversations(ctx, fixture.local, fixture.client, open, nil, checkout, nil, &stderr)
	}()
	defer func() {
		cancel()
		<-done
		if strings.Contains(stderr.String(), "Fleet conversation stopped:") {
			t.Errorf("deliberate stop reported as a failure: %s", stderr.String())
		}
	}()
	defer close(release)
	desired := []storage.FleetConversation{{Conversation: *fixture.chat}}
	send := func(chats []storage.FleetConversation) {
		t.Helper()
		select {
		case fixture.snapshots <- chats:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		select {
		case <-reconciled:
		case <-ctx.Done():
			t.Fatal("snapshot was not reconciled")
		}
	}
	waitStart := func() {
		t.Helper()
		select {
		case <-starts:
		case <-time.After(5 * time.Second):
			t.Fatal("conversation did not start")
		}
	}
	send(desired)
	waitStart()
	// The stop cannot finish until release, so the conversation is still
	// active when it becomes desired again.
	send(nil)
	send(desired)
	release <- struct{}{}
	waitStart()
}

func TestFleetResetStartsNextGenerationAfterOldWorkerFails(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	f := newFleetFixture(t, ctx)
	started := make(chan int64, 2)
	release := make(chan struct{})
	open := func(ctx context.Context, run storage.WorkerRun, _ conversation.Sink) (providers.Session, error) {
		started <- run.ThreadGeneration
		if run.ThreadGeneration == f.chat.Generation {
			select {
			case <-release:
				return nil, &gatewayclient.HTTPError{Status: http.StatusConflict}
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return &blockingCloseSession{done: make(chan struct{}), release: release}, nil
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		runFleetConversations(ctx, f.local, f.client, open, nil, func(string, string) string { return f.directory }, nil, io.Discard)
	}()
	defer func() { cancel(); <-done }()
	select {
	case f.snapshots <- []storage.FleetConversation{{Conversation: *f.chat}}:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	expectStart := func(generation int64) {
		t.Helper()
		select {
		case got := <-started:
			if got != generation {
				t.Fatalf("started generation %d, want %d", got, generation)
			}
		case <-ctx.Done():
			t.Fatalf("generation %d did not start: %v", generation, ctx.Err())
		}
	}
	expectStart(f.chat.Generation)
	if err := f.remote.ResetFleetConversation(ctx, "demo", f.chat.ID, f.principal, false, f.chat.Generation); err != nil {
		t.Fatal(err)
	}
	// Deliver the fenced provider exit before the host sees the reset snapshot.
	close(release)
	expectStart(f.chat.Generation + 1)
}
