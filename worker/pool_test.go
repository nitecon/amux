package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/auth"
	"github.com/nitecon/amux/controllers"
	"github.com/nitecon/amux/fism"
	server "github.com/nitecon/amux/gateway"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/providers"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/conversation"
	"github.com/nitecon/amux/worker/identity/agent"
	"github.com/nitecon/amux/worktrees"
)

func resolveAdhocPoolCheckout(ctx context.Context, directory string) (projectid.Identity, error) {
	if err := ctx.Err(); err != nil {
		return projectid.Identity{}, err
	}
	return projectid.FromParts(directory, "")
}

type poolFixtureSession struct {
	done        chan struct{}
	closeOnce   atomic.Bool
	sink        conversation.Sink
	started     chan string
	release     <-chan struct{}
	promptCount atomic.Int32
}

func (s *poolFixtureSession) Prompt(ctx context.Context, text string) (string, error) {
	s.promptCount.Add(1)
	select {
	case s.started <- text:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-s.release:
	}
	if err := s.sink(ctx, conversation.Event{Kind: "turn_completed", SessionID: "pool-native", Status: "end_turn"}); err != nil {
		return "", err
	}
	return "end_turn", nil
}

func (s *poolFixtureSession) ResolvePermission(context.Context, string, string) error { return nil }
func (s *poolFixtureSession) Done() <-chan struct{}                                   { return s.done }
func (s *poolFixtureSession) Err() error                                              { return nil }
func (s *poolFixtureSession) Close() error {
	if s.closeOnce.CompareAndSwap(false, true) {
		close(s.done)
	}
	return nil
}

type poolOfflineTransport struct {
	base           http.RoundTripper
	offline        atomic.Bool
	recalls        atomic.Int32
	invalidRecall  atomic.Bool
	followUpRecall atomic.Bool
}

func (t *poolOfflineTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if t.offline.Load() {
		return nil, errors.New("temporary gateway outage")
	}
	// This pool lifecycle fixture does not depend on model installation or
	// inference latency. The separate recall tests exercise those failures.
	if r.Method == http.MethodPost && r.URL.Path == "/v1/projects/pool-flow/memories/search" {
		t.recalls.Add(1)
		defer r.Body.Close()
		var query struct {
			Query string `json:"query"`
			Limit int    `json:"limit"`
		}
		if err := json.NewDecoder(r.Body).Decode(&query); err != nil || strings.TrimSpace(query.Query) == "" || query.Limit != 5 {
			t.invalidRecall.Store(true)
			return nil, errors.New("invalid pool fixture recall request")
		}
		if query.Query == "What did you change?" {
			t.followUpRecall.Store(true)
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"project_ident":"pool-flow","model_identity":"fixture","results":[]}`)), Request: r}, nil
	}
	return t.base.RoundTrip(r)
}

func TestPoolFixtureRecallRespectsOfflineState(t *testing.T) {
	transport := &poolOfflineTransport{base: http.DefaultTransport}
	request := httptest.NewRequest(http.MethodPost, "http://fixture.invalid/v1/projects/pool-flow/memories/search", strings.NewReader(`{"query":"fixture prompt","limit":5}`))
	response, err := transport.RoundTrip(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var body struct {
		Results []json.RawMessage `json:"results"`
	}
	if response.StatusCode != http.StatusOK || json.NewDecoder(response.Body).Decode(&body) != nil || body.Results == nil || len(body.Results) != 0 || transport.recalls.Load() != 1 {
		t.Fatalf("response=%d body=%+v count=%d", response.StatusCode, body, transport.recalls.Load())
	}
	transport.offline.Store(true)
	if _, err := transport.RoundTrip(request); err == nil || transport.recalls.Load() != 1 {
		t.Fatalf("offline recall: count=%d err=%v", transport.recalls.Load(), err)
	}
}

type loseFirstPresenceAck struct {
	base     http.RoundTripper
	calls    atomic.Int32
	observed chan storage.PresenceReport
}

func (t *loseFirstPresenceAck) RoundTrip(r *http.Request) (*http.Response, error) {
	if t.observed != nil && r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/worker-presence") {
		forward, body, err := captureRequestBody(r)
		if err != nil {
			return nil, err
		}
		var report storage.PresenceReport
		err = json.Unmarshal(body, &report)
		if err != nil {
			return nil, err
		}
		t.observed <- report
		r = forward
	}
	response, err := t.base.RoundTrip(r)
	if err == nil && r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/worker-presence") && t.calls.Add(1) == 1 {
		response.Body.Close()
		return nil, errors.New("presence acknowledgement lost")
	}
	return response, err
}

func TestPoolPresenceRetriesOnePersistedSequenceAndUsesCurrentRunOwner(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	remote, err := openWorkerFixture(ctx, filepath.Join(t.TempDir(), "remote.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer remote.Close()
	if err = remote.InsertProject(ctx, storage.Project{Ident: "pool-test", ChannelName: "pool-test", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	task, err := remote.InsertTask(ctx, storage.TaskInsert{Project: "pool-test", Title: "Native assignment", Reporter: "test"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	handler, err := server.NewHandler(remote, "pool-secret")
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(handler)
	defer host.Close()
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	transport := &loseFirstPresenceAck{base: http.DefaultTransport, observed: make(chan storage.PresenceReport, 4)}
	client, err := gatewayclient.New(host.URL, "pool-secret", &http.Client{Transport: transport})
	if err != nil {
		t.Fatal(err)
	}
	local, err := openWorkerFixture(ctx, filepath.Join(t.TempDir(), "local.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer local.Close()
	osName := runtime.GOOS
	if osName == "darwin" {
		osName = "macos"
	}
	pool, err := local.CreateWorkerPool(ctx, storage.WorkerPool{ID: uuid.NewString(), Server: host.URL, Project: "pool-test", Directory: t.TempDir(), Provider: "codex", OS: osName})
	if err != nil {
		t.Fatal(err)
	}
	slots, err := local.WorkerPoolSlots(ctx, pool.ID)
	if err != nil || len(slots) != 1 {
		t.Fatalf("slots = %+v, err = %v", slots, err)
	}
	conversation, err := remote.CreateConversation(ctx, "pool-test", task.ID, &slots[0].Owner)
	if err != nil {
		t.Fatal(err)
	}
	run := storage.WorkerRun{ID: uuid.NewString(), Server: host.URL, Project: pool.Project, ConversationID: conversation.ID, Directory: pool.Directory, Owner: slots[0].Owner}
	if err = local.AttachWorkerPoolRun(ctx, pool.ID, slots[0].ID, run); err != nil {
		t.Fatal(err)
	}
	prepared, err := local.PrepareWorkerInstance(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err = local.ActivateWorkerInstance(ctx, run.ID, prepared.PendingInstanceID); err != nil {
		t.Fatal(err)
	}
	clientRun := uuid.NewString()
	config := PoolConfig{Store: local, Client: client, PoolID: pool.ID, ClientRun: clientRun}
	if err = poolPresence(ctx, config, *pool, slots[0], true); err != nil {
		t.Fatal(err)
	}
	updatedSlots, err := local.WorkerPoolSlots(ctx, pool.ID)
	if err != nil {
		t.Fatal(err)
	}
	updatedRun, err := local.WorkerRun(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updatedSlots[0].ReportSequence != 1 || updatedSlots[0].Owner != updatedRun.Owner {
		t.Fatalf("report sequence/owner = %d/%+v, want 1/%+v", updatedSlots[0].ReportSequence, updatedSlots[0].Owner, updatedRun.Owner)
	}
	if transport.calls.Load() != 2 {
		t.Fatalf("presence requests = %d, want one lost ack and one retry", transport.calls.Load())
	}
	for i := 0; i < 2; i++ {
		select {
		case report := <-transport.observed:
			if report.ClientRun == nil || *report.ClientRun != clientRun || report.Sequence != 1 {
				t.Fatalf("retry changed lifetime or report identity: %+v", report)
			}
		default:
			t.Fatal("missing captured presence request")
		}
	}
	presence, err := taskAgentPresence(ctx, remote, pool.Project)
	if err != nil || len(presence) != 1 || presence[0].Origin != updatedRun.Owner || !presence[0].Busy || presence[0].AutoAssign {
		t.Fatalf("reported presence = %+v, err = %v", presence, err)
	}
	if presence[0].Generation == nil || *presence[0].Generation != updatedRun.Owner.InstanceID {
		t.Fatalf("target generation did not follow the current execution: %+v", presence[0])
	}
	omitPoolSlot(config, *pool, slots[0])
	select {
	case report := <-transport.observed:
		if report.ClientRun == nil || *report.ClientRun != clientRun || report.Sequence != 2 || len(report.Agents) != 0 {
			t.Fatalf("shutdown report changed lifetime: %+v", report)
		}
	default:
		t.Fatal("missing shutdown presence request")
	}
}

func TestRunPoolFinishesTaskBeforeReusingSlotAndSurvivesOfflinePrompt(t *testing.T) {
	tests := []struct {
		name     string
		streamed bool
	}{
		{name: "polling", streamed: false},
		{name: "streamed", streamed: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) { testRunPoolFollowUps(t, tt.streamed) })
	}
}

func testRunPoolFollowUps(t *testing.T, streamed bool) {
	t.Helper()

	setupCtx := t.Context()
	remote, err := openWorkerFixture(setupCtx, filepath.Join(t.TempDir(), "remote.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer remote.Close()
	if err = remote.InsertProject(setupCtx, storage.Project{Ident: "pool-flow", ChannelName: "pool-flow", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	first, err := remote.InsertTask(setupCtx, storage.TaskInsert{Project: "pool-flow", Title: "First assigned task", Reporter: "test"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	second, err := remote.InsertTask(setupCtx, storage.TaskInsert{Project: "pool-flow", Title: "Second assigned task", Reporter: "test"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	handler, err := server.NewHandler(remote, "pool-flow-secret")
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(handler)
	defer host.Close()
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	transport := &poolOfflineTransport{base: http.DefaultTransport}
	client, err := gatewayclient.New(host.URL, "pool-flow-secret", &http.Client{Transport: transport})
	if err != nil {
		t.Fatal(err)
	}
	local, err := openWorkerFixture(setupCtx, filepath.Join(t.TempDir(), "local.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer local.Close()
	osName := runtime.GOOS
	if osName == "darwin" {
		osName = "macos"
	}
	pool, err := local.CreateWorkerPool(setupCtx, storage.WorkerPool{ID: uuid.NewString(), Server: host.URL, Project: "pool-flow", Directory: t.TempDir(), Provider: "codex", OS: osName})
	if err != nil {
		t.Fatal(err)
	}
	slots, err := local.WorkerPoolSlots(setupCtx, pool.ID)
	if err != nil || len(slots) != 1 {
		t.Fatalf("slots = %+v, err = %v", slots, err)
	}
	// Start the fixed action deadline after fixture setup so Windows database and
	// server startup time does not reduce the time allowed for pool behavior.
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	executionStarted := time.Now()
	firstRelease := make(chan struct{})
	secondRelease := make(chan struct{})
	close(secondRelease)
	sessions := make(chan *poolFixtureSession, 2)
	var opened atomic.Int32
	openedRuns := make(chan storage.WorkerRun, 3)
	open := func(_ context.Context, run storage.WorkerRun, sink conversation.Sink) (providers.Session, error) {
		release := firstRelease
		if opened.Add(1) > 1 {
			release = secondRelease
		}
		session := &poolFixtureSession{done: make(chan struct{}), sink: sink, started: make(chan string, 1), release: release}
		if err := sink(ctx, conversation.Event{Kind: "session_ready", SessionID: "pool-native"}); err != nil {
			return nil, err
		}
		openedRuns <- run
		sessions <- session
		return session, nil
	}
	poolCtx, stopPool := context.WithCancel(ctx)
	if streamed {
		watchDone := make(chan struct{})
		go func() {
			defer close(watchDone)
			WatchAssignments(poolCtx, local, client)
		}()
		defer func() {
			stopPool()
			<-watchDone
		}()
	}
	poolDone := make(chan error, 1)
	go func() {
		defer close(poolDone)
		poolDone <- RunPool(poolCtx, PoolConfig{Store: local, Client: client, resolvePresenceCheckout: resolveAdhocPoolCheckout, PoolID: pool.ID, Open: open, StreamAssignments: streamed, PollInterval: 10 * time.Millisecond, HeartbeatInterval: 20 * time.Millisecond})
	}()
	defer func() {
		stopPool()
		select {
		case <-poolDone:
		case <-time.After(3 * time.Second):
			t.Error("worker pool did not stop")
		}
	}()
	waitFor := func(label string, condition func() (bool, error)) {
		t.Helper()
		for {
			ok, err := condition()
			if err != nil {
				t.Fatalf("waiting for %s after %s: %v", label, time.Since(executionStarted), err)
			}
			if ok {
				return
			}
			select {
			case <-ctx.Done():
				t.Fatalf("timed out waiting for %s", label)
			case err := <-poolDone:
				t.Fatalf("pool exited waiting for %s: %v", label, err)
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	waitFor("initial source presence", func() (bool, error) {
		presence, err := taskAgentPresence(ctx, remote, pool.Project)
		return len(presence) == 1, err
	})
	if err = remote.ReconcileAssignments(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	var firstConversation string
	waitFor("first provider prompt", func() (bool, error) {
		conversations, err := remote.TaskConversations(ctx, pool.Project, first.ID, "", 10)
		if err == nil && len(conversations) == 1 {
			firstConversation = conversations[0].ID
		}
		return firstConversation != "" && len(sessions) == 1, err
	})
	firstSession := <-sessions
	select {
	case <-firstSession.started:
	case <-ctx.Done():
		t.Fatal("first prompt did not start")
	}
	transport.offline.Store(true)
	select {
	case <-firstSession.done:
		t.Fatal("offline reporting stopped the active provider")
	case <-time.After(150 * time.Millisecond):
	}
	transport.offline.Store(false)
	close(firstRelease)
	waitFor("first provider turn completion", func() (bool, error) {
		events, err := remote.ConversationEvents(ctx, pool.Project, firstConversation, 0, 100)
		for _, event := range events {
			if event.Event.Kind == "turn_completed" {
				task, taskErr := remote.Task(ctx, pool.Project, first.ID)
				return taskErr == nil && task.Task.Status == "in_progress", taskErr
			}
		}
		return false, err
	})
	firstDetail, err := remote.Task(ctx, pool.Project, first.ID)
	if err != nil || firstDetail.Task.Status != "in_progress" {
		t.Fatalf("turn completion changed task status: %+v, err = %v", firstDetail, err)
	}
	review := "Accept the worker's submitted result."
	if _, err = remote.UpdateTaskWorkflow(ctx, pool.Project, first.ID, storage.TaskWorkflowUpdate{
		Status: "user_review", ReviewAction: &review, Changeset: json.RawMessage("null"),
	}, firstDetail.Task.OwnerOrigin); err != nil {
		t.Fatal(err)
	}
	waitFor("first run to flush and release the slot", func() (bool, error) {
		fresh, err := local.WorkerPoolSlots(ctx, pool.ID)
		if err != nil || len(fresh) != 1 || fresh[0].RunID != "" {
			return false, err
		}
		presence, err := taskAgentPresence(ctx, remote, pool.Project)
		if err != nil {
			return false, err
		}
		for _, agent := range presence {
			if agent.Origin == fresh[0].Owner && agent.State == "idle" && !agent.Busy && agent.AutoAssign {
				return true, nil
			}
		}
		return false, nil
	})
	firstRun := <-openedRuns
	followUpID := uuid.NewString()
	const followUp = "What did you change?"
	if err := client.Enqueue(ctx, pool.Project, firstConversation, followUpID, conversation.Command{Kind: "prompt", Text: followUp}); err != nil {
		t.Fatal(err)
	}
	waitFor("original provider session to reopen", func() (bool, error) {
		return len(sessions) == 1, nil
	})
	resumedSession := <-sessions
	resumedRun := <-openedRuns
	if resumedRun.ID != firstRun.ID || resumedRun.ConversationID != firstConversation ||
		resumedRun.NativeSessionID != "pool-native" || resumedRun.Owner.SessionID != firstRun.Owner.SessionID ||
		resumedRun.Owner.InstanceID == firstRun.Owner.InstanceID {
		t.Fatalf("follow-up opened the wrong provider session: %+v", resumedRun)
	}
	select {
	case text := <-resumedSession.started:
		if text != followUp {
			t.Fatalf("resumed provider received %q, want %q", text, followUp)
		}
	case <-ctx.Done():
		t.Fatalf("follow-up did not reach the original provider session after %s (recall requests: %d)", time.Since(executionStarted), transport.recalls.Load())
	}
	waitFor("follow-up result in the original conversation", func() (bool, error) {
		commands, err := remote.ConversationCommands(ctx, pool.Project, firstConversation, 0, 100)
		for _, command := range commands {
			if command.ID == followUpID && command.State == "done" {
				events, err := remote.ConversationEvents(ctx, pool.Project, firstConversation, 0, 100)
				for _, event := range events {
					if event.Event.Kind == "user_message" && event.Event.MessageID == followUpID && event.Event.Text == followUp {
						return true, nil
					}
				}
				return false, err
			}
		}
		return false, err
	})
	firstDetail, err = remote.Task(ctx, pool.Project, first.ID)
	if err != nil || firstDetail.Task.Status != "user_review" {
		t.Fatalf("follow-up changed task workflow: %+v, err = %v", firstDetail, err)
	}
	// The follow-up ran as the first task's agent. The slot then offers a new
	// session, so the next task starts on a new agent.
	waitFor("follow-up slot to return to idle", func() (bool, error) {
		fresh, err := local.WorkerPoolSlots(ctx, pool.ID)
		if err != nil || len(fresh) != 1 || fresh[0].RunID != "" || fresh[0].Owner.SessionID == firstRun.Owner.SessionID {
			return false, err
		}
		presence, err := taskAgentPresence(ctx, remote, pool.Project)
		for _, agent := range presence {
			if agent.Origin == fresh[0].Owner && agent.State == "idle" && agent.AutoAssign && !agent.Busy {
				return true, nil
			}
		}
		return false, err
	})
	if err = remote.ReconcileAssignments(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	waitFor("second provider prompt", func() (bool, error) {
		conversations, err := remote.TaskConversations(ctx, pool.Project, second.ID, "", 10)
		return err == nil && len(conversations) == 1 && len(sessions) == 1, err
	})
	secondSession := <-sessions
	select {
	case <-secondSession.started:
	case <-ctx.Done():
		t.Fatalf("second prompt did not start after %s (recall requests: %d)", time.Since(executionStarted), transport.recalls.Load())
	}
	secondConversations, err := remote.TaskConversations(ctx, pool.Project, second.ID, "", 10)
	if err != nil || len(secondConversations) != 1 {
		t.Fatalf("second assignment conversations = %+v, err = %v", secondConversations, err)
	}
	// Session events are queued locally and flushed asynchronously, so wait
	// for the upload before counting; open calls guard against a reopen.
	readyCount := 0
	waitFor("second session_ready upload", func() (bool, error) {
		events, err := remote.ConversationEvents(ctx, pool.Project, secondConversations[0].ID, 0, 100)
		readyCount = 0
		for _, event := range events {
			if event.Event.Kind == "session_ready" {
				readyCount++
			}
		}
		return readyCount > 0, err
	})
	if readyCount != 1 || opened.Load() != 3 {
		t.Fatalf("second task native session_ready events = %d, open calls = %d, want 1 and 3", readyCount, opened.Load())
	}
	if got := transport.recalls.Load(); got != 3 || transport.invalidRecall.Load() || !transport.followUpRecall.Load() {
		t.Fatalf("recall requests = %d, invalid=%v, follow-up=%v; want one valid request per prompt", got, transport.invalidRecall.Load(), transport.followUpRecall.Load())
	}
	stopPool()
	select {
	case err := <-poolDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("pool did not stop before heartbeat audit")
	}
	registry, err := fism.NewRegistry([]fism.EventDefinition{controllers.ClientHeartbeatDefinition()}, []fism.ControllerDefinition{{
		ID: "lifetime-observer", Subscriptions: []fism.Subscription{{Event: controllers.ClientHeartbeatID, MinVersion: 1, MaxVersion: 1}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	for {
		n, err := remote.DrainRouterHeartbeatOutbox(ctx, registry, 200)
		if err != nil {
			t.Fatal(err)
		}
		if n < 200 {
			break
		}
	}
	var cursor int64
	var lifetime string
	reports := 0
	for {
		events, err := remote.RouterEvents(ctx, cursor, 200)
		if err != nil {
			t.Fatal(err)
		}
		for _, event := range events {
			cursor = event.Seq
			if event.ID != controllers.ClientHeartbeatID {
				continue
			}
			var heartbeat struct {
				Run string `json:"client_run"`
			}
			if err := json.Unmarshal(event.Payload, &heartbeat); err != nil {
				t.Fatal(err)
			}
			parsed, err := uuid.Parse(heartbeat.Run)
			if err != nil || parsed.String() != heartbeat.Run || (lifetime != "" && heartbeat.Run != lifetime) {
				t.Fatalf("worker lifetime changed across offline recovery or task reuse: %s", event.Payload)
			}
			lifetime = heartbeat.Run
			reports++
		}
		if len(events) < 200 {
			break
		}
	}
	if reports < 2 {
		t.Fatalf("expected multiple reports through worker lifetime, got %d", reports)
	}
}

// rejectingSession models a resumed native session whose saved context the
// provider can no longer accept: every turn fails immediately.
type rejectingSession struct {
	done    chan struct{}
	once    atomic.Bool
	prompts atomic.Int32
}

func (s *rejectingSession) Prompt(context.Context, string) (string, error) {
	s.prompts.Add(1)
	return "", errors.New("Claude turn failed (session pool-native, status success): Prompt is too long · automatic compaction failed")
}
func (s *rejectingSession) ResolvePermission(context.Context, string, string) error { return nil }
func (s *rejectingSession) Done() <-chan struct{}                                   { return s.done }
func (s *rejectingSession) Err() error                                              { return nil }
func (s *rejectingSession) Close() error {
	if s.once.CompareAndSwap(false, true) {
		close(s.done)
	}
	return nil
}

func TestPoolParksRunWhenProviderRejectsSavedConversation(t *testing.T) {
	setup := t.Context()
	remote, err := openWorkerFixture(setup, filepath.Join(t.TempDir(), "remote.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer remote.Close()
	if err = remote.InsertProject(setup, storage.Project{Ident: "limit", ChannelName: "limit", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	task, err := remote.InsertTask(setup, storage.TaskInsert{Project: "limit", Title: "Oversized conversation", Reporter: "test"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	handler, err := server.NewHandler(remote, "limit-secret")
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(handler)
	defer host.Close()
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	client, err := gatewayclient.New(host.URL, "limit-secret", &http.Client{Transport: &poolOfflineTransport{base: http.DefaultTransport}})
	if err != nil {
		t.Fatal(err)
	}
	local, err := openWorkerFixture(setup, filepath.Join(t.TempDir(), "local.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer local.Close()
	osName := runtime.GOOS
	if osName == "darwin" {
		osName = "macos"
	}
	pool, err := local.CreateWorkerPool(setup, storage.WorkerPool{ID: uuid.NewString(), Server: host.URL, Project: "limit", Directory: t.TempDir(), Provider: "claude", OS: osName})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	session := &rejectingSession{done: make(chan struct{})}
	open := func(ctx context.Context, _ storage.WorkerRun, sink conversation.Sink) (providers.Session, error) {
		if err := sink(ctx, conversation.Event{Kind: "session_ready", SessionID: "pool-native"}); err != nil {
			return nil, err
		}
		return session, nil
	}
	poolCtx, stop := context.WithCancel(ctx)
	poolDone := make(chan error, 1)
	go func() {
		poolDone <- RunPool(poolCtx, PoolConfig{Store: local, Client: client, resolvePresenceCheckout: resolveAdhocPoolCheckout, PoolID: pool.ID, Open: open, PollInterval: 10 * time.Millisecond, HeartbeatInterval: 20 * time.Millisecond})
	}()
	defer func() {
		stop()
		select {
		case <-poolDone:
		case <-time.After(3 * time.Second):
			t.Error("worker pool did not stop")
		}
	}()
	waitFor := func(label string, condition func() (bool, error)) {
		t.Helper()
		for {
			ok, err := condition()
			if err != nil {
				t.Fatalf("waiting for %s: %v", label, err)
			}
			if ok {
				return
			}
			select {
			case <-ctx.Done():
				t.Fatalf("timed out waiting for %s", label)
			case err := <-poolDone:
				t.Fatalf("pool exited waiting for %s: %v", label, err)
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	waitFor("presence", func() (bool, error) { p, e := taskAgentPresence(ctx, remote, pool.Project); return len(p) == 1, e })
	if err = remote.ReconcileAssignments(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	waitFor("task question and idle slot", func() (bool, error) {
		detail, err := remote.Task(ctx, pool.Project, task.ID)
		if err != nil || !detail.Task.WaitingOnUser {
			return false, err
		}
		slots, err := local.WorkerPoolSlots(ctx, pool.ID)
		return err == nil && len(slots) == 1 && slots[0].RunID == "", err
	})
	questions, err := remote.OpenTaskQuestions(ctx, pool.Project)
	if err != nil || len(questions) != 1 || !strings.Contains(questions[0].Question, "Prompt is too long") {
		t.Fatalf("questions = %+v, err = %v", questions, err)
	}
	// The parked run must not retry the failing provider in a loop.
	time.Sleep(200 * time.Millisecond)
	if got := session.prompts.Load(); got != 1 {
		t.Fatalf("provider prompts = %d, want 1", got)
	}
}

// The fixture injects an enrolled machine context and slot ordinal while using
// loopback bearer HTTP; no provider executable or machine credentials are used.
type enrolledFixtureTransport struct {
	base          http.RoundTripper
	conflicts     chan string
	invalidRecall *atomic.Bool
	recallCalls   *atomic.Int32
}

func (t enrolledFixtureTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	// This recovery fixture does not depend on model availability or retrieval
	// latency. Recall behavior is exercised separately.
	if r.Method == http.MethodPost && r.URL.Path == "/v1/projects/fixture/memories/search" {
		if t.recallCalls != nil {
			t.recallCalls.Add(1)
		}
		defer r.Body.Close()
		var query struct {
			Query string `json:"query"`
			Limit int    `json:"limit"`
		}
		if err := json.NewDecoder(r.Body).Decode(&query); err != nil || strings.TrimSpace(query.Query) == "" || query.Limit != 5 {
			if t.invalidRecall != nil {
				t.invalidRecall.Store(true)
			}
			return nil, errors.New("invalid follow-up fixture recall request")
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"project_ident":"fixture","model_identity":"fixture","results":[]}`)), Request: r}, nil
	}
	if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/task-targets") {
		forward, body, err := captureRequestBody(r)
		if err != nil {
			return nil, err
		}
		var object map[string]json.RawMessage
		if err = json.Unmarshal(body, &object); err != nil {
			return nil, err
		}
		object["slot"] = json.RawMessage("0")
		body, err = json.Marshal(object)
		if err != nil {
			return nil, err
		}
		forward.Body = io.NopCloser(bytes.NewReader(body))
		forward.ContentLength = int64(len(body))
		r = forward
	}
	response, err := t.base.RoundTrip(r)
	if err == nil && response.StatusCode == http.StatusConflict {
		body, readErr := io.ReadAll(response.Body)
		if readErr != nil {
			return nil, readErr
		}
		response.Body.Close()
		response.Body = io.NopCloser(bytes.NewReader(body))
		select {
		case t.conflicts <- fmt.Sprintf("%s %s session=%s instance=%s body=%s", r.Method, r.URL.Path, r.Header.Get("X-Agent-Session-Id"), r.Header.Get("X-Agent-Instance-Id"), body):
		default:
		}
	}
	return response, err
}
func TestPoolFollowUpAdvertisesResumedInstanceForEnrolledTaskComment(t *testing.T) {
	testPoolFollowUpPresence(t, "")
}

func TestPoolFollowUpRecoversLostResumeAcknowledgement(t *testing.T) {
	for _, phase := range []string{"before_activation", "before_slot_adoption"} {
		t.Run(phase, func(t *testing.T) { testPoolFollowUpPresence(t, phase) })
	}
}

func TestPoolResumesAnsweredQuestion(t *testing.T) { testPoolFollowUpPresence(t, "question") }

func TestPoolResumesAnsweredQuestionBeforeNewWork(t *testing.T) {
	testPoolFollowUpPresence(t, "question_priority")
}

func testPoolFollowUpPresence(t *testing.T, interruption string) {
	questionMode := interruption == "question" || interruption == "question_priority"
	setup := t.Context()
	remote, err := openWorkerFixture(setup, filepath.Join(t.TempDir(), "remote.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer remote.Close()
	if err = remote.InsertProject(setup, storage.Project{Ident: "fixture", ChannelName: "fixture", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	task, err := remote.InsertTask(setup, storage.TaskInsert{Project: "fixture", Title: "fixture task", Reporter: "user"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	gateway, err := server.NewHandler(remote, "fixture-key")
	if err != nil {
		t.Fatal(err)
	}
	defer gateway.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	machine := uuid.NewString()
	var dropResume atomic.Bool
	var dropPresence atomic.Bool
	dropped := make(chan struct{}, 1)
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/worker-presence" && dropPresence.Load() {
			http.Error(w, "fixture simulates process loss", http.StatusBadRequest)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/resume") && dropResume.CompareAndSwap(true, false) {
			recorder := httptest.NewRecorder()
			gateway.ServeHTTP(recorder, r.WithContext(auth.WithEnrolledMachine(r.Context(), machine)))
			if recorder.Code != http.StatusOK {
				t.Errorf("resume returned %d before lost acknowledgement", recorder.Code)
			}
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Errorf("hijack resume response: %v", err)
				return
			}
			_ = conn.Close()
			dropPresence.Store(true)
			dropped <- struct{}{}
			return
		}
		gateway.ServeHTTP(w, r.WithContext(auth.WithEnrolledMachine(r.Context(), machine)))
	}))
	defer host.Close()
	conflicts := make(chan string, 32)
	var invalidRecall atomic.Bool
	var recallCalls atomic.Int32
	defer func() {
		if invalidRecall.Load() {
			t.Error("follow-up recall request had an invalid query or limit")
		}
	}()
	client, err := gatewayclient.New(host.URL, "fixture-key", &http.Client{Transport: enrolledFixtureTransport{base: http.DefaultTransport, conflicts: conflicts, invalidRecall: &invalidRecall, recallCalls: &recallCalls}})
	if err != nil {
		t.Fatal(err)
	}
	local, err := openWorkerFixture(setup, filepath.Join(t.TempDir(), "local.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer local.Close()
	osName := runtime.GOOS
	if osName == "darwin" {
		osName = "macos"
	}
	pool, err := local.CreateWorkerPool(setup, storage.WorkerPool{ID: uuid.NewString(), Server: host.URL, Project: "fixture", Directory: t.TempDir(), Provider: "codex", OS: osName})
	if err != nil {
		t.Fatal(err)
	}
	firstRelease := make(chan struct{})
	if !questionMode {
		close(firstRelease)
	}
	followRelease := make(chan struct{})
	opened := make(chan storage.WorkerRun, 2)
	sessions := make(chan *poolFixtureSession, 2)
	openPresence := make(chan bool, 1)
	var opens atomic.Int32
	open := func(ctx context.Context, run storage.WorkerRun, sink conversation.Sink) (providers.Session, error) {
		release := firstRelease
		if opens.Add(1) > 1 {
			release = followRelease
			entries, err := taskAgentPresence(ctx, remote, pool.Project)
			if err != nil {
				return nil, err
			}
			found := false
			for _, entry := range entries {
				found = found || entry.Origin == run.Owner && entry.Busy
			}
			openPresence <- found
		}
		session := &poolFixtureSession{done: make(chan struct{}), sink: sink, started: make(chan string, 1), release: release}
		if err := sink(ctx, conversation.Event{Kind: "session_ready", SessionID: "pool-native"}); err != nil {
			return nil, err
		}
		opened <- run
		sessions <- session
		return session, nil
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	poolCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		done <- RunPool(poolCtx, PoolConfig{Store: local, Client: client, resolvePresenceCheckout: resolveAdhocPoolCheckout, PoolID: pool.ID, Open: open, PollInterval: 10 * time.Millisecond, HeartbeatInterval: time.Second})
	}()
	poolStopped := false
	followReleased := false
	defer func() {
		if !followReleased {
			close(followRelease)
		}
		stop()
		if poolStopped {
			return
		}
		select {
		case <-done:
			poolStopped = true
		case <-time.After(3 * time.Second):
			t.Error("pool did not stop")
		}
	}()
	wait := func(label string, check func() (bool, error)) {
		t.Helper()
		for {
			ok, err := check()
			if err != nil {
				t.Fatalf("%s: %v", label, err)
			}
			if ok {
				return
			}
			select {
			case err := <-done:
				poolStopped = true
				for len(conflicts) > 0 {
					t.Logf("conflict: %s", <-conflicts)
				}
				t.Fatalf("pool stopped during %s: %v", label, err)
			case <-ctx.Done():
				t.Fatalf("%s: %v", label, ctx.Err())
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	wait("presence", func() (bool, error) { p, e := taskAgentPresence(ctx, remote, pool.Project); return len(p) == 1, e })
	if err = remote.ReconcileAssignments(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	wait("first session", func() (bool, error) { return len(opened) > 0, nil })
	first := <-opened
	firstSession := <-sessions
	select {
	case <-firstSession.started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	wait("native session", func() (bool, error) {
		conv, e := client.Conversation(ctx, pool.Project, first.ConversationID)
		return e == nil && conv.NativeSessionID == "pool-native", e
	})
	detail, err := remote.Task(ctx, pool.Project, task.ID)
	if err != nil || detail.Task.OwnerOrigin == nil {
		t.Fatalf("task %+v %v", detail, err)
	}
	var question *storage.TaskQuestion
	wantStatus := "user_review"
	if questionMode {
		wantStatus = "in_progress"
		question, err = remote.AskTaskQuestion(ctx, pool.Project, task.ID, "Which branch?", nil, detail.Task.OwnerOrigin)
		if err != nil {
			t.Fatal(err)
		}
		close(firstRelease)
	} else {
		review := "review submitted work"
		if _, err = remote.UpdateTaskWorkflow(ctx, pool.Project, task.ID, storage.TaskWorkflowUpdate{Status: "user_review", ReviewAction: &review, Changeset: json.RawMessage("null")}, detail.Task.OwnerOrigin); err != nil {
			t.Fatal(err)
		}
	}
	wait("idle slot", func() (bool, error) {
		slots, e := local.WorkerPoolSlots(ctx, pool.ID)
		if e != nil {
			return false, e
		}
		return len(slots) == 1 && slots[0].RunID == "", nil
	})
	if interruption == "question_priority" {
		stop()
		select {
		case <-done:
			poolStopped = true
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		queued, err := remote.InsertTask(ctx, storage.TaskInsert{Project: pool.Project, Title: "New work competing with answered task", Reporter: "user"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		slots, err := local.WorkerPoolSlots(ctx, pool.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := poolPresence(ctx, PoolConfig{Store: local, Client: client}, *pool, slots[0], false); err != nil {
			t.Fatal(err)
		}
		if err := remote.ReconcileAssignments(ctx, time.Now()); err != nil {
			t.Fatal(err)
		}
		assigned, err := remote.Task(ctx, pool.Project, queued.ID)
		if err != nil || assigned.Task.OwnerOrigin == nil {
			t.Fatalf("competing task was not assigned: %+v %v", assigned, err)
		}
	}
	if question != nil {
		_, err = remote.AnswerTaskQuestion(ctx, pool.Project, task.ID, question.ID, "Use main.")
	} else {
		err = client.Enqueue(ctx, pool.Project, first.ConversationID, uuid.NewString(), conversation.Command{Kind: "prompt", Text: "follow up"})
	}
	if err != nil {
		t.Fatal(err)
	}
	if interruption == "question_priority" {
		poolCtx, stop = context.WithCancel(ctx)
		done = make(chan error, 1)
		poolStopped = false
		go func() {
			done <- RunPool(poolCtx, PoolConfig{Store: local, Client: client, resolvePresenceCheckout: resolveAdhocPoolCheckout, PoolID: pool.ID, Open: open, PollInterval: 10 * time.Millisecond, HeartbeatInterval: time.Second})
		}()
	}
	wait("resumed provider", func() (bool, error) { return len(opened) > 0, nil })
	resumed := <-opened
	if !<-openPresence {
		t.Fatal("resumed owner was not advertised before provider open")
	}
	session := <-sessions
	select {
	case <-session.started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if recallCalls.Load() < 2 {
		t.Fatal("fixture did not intercept initial and resumed recall")
	}
	if resumed.ID != first.ID || resumed.Owner.InstanceID == first.Owner.InstanceID || resumed.NativeSessionID != "pool-native" {
		t.Fatalf("resume identity first=%+v resumed=%+v", first, resumed)
	}
	// Wait for several real heartbeat cycles while the resumed prompt stays open.
	startSlots, err := local.WorkerPoolSlots(ctx, pool.ID)
	if err != nil {
		t.Fatal(err)
	}
	// The resumed agent runs beside the pool's new idle slot.
	hosting, hosted := sessionSlot(startSlots, resumed.Owner.SessionID)
	if !hosted || len(startSlots) != 2 {
		t.Fatalf("resumed agent has no slot beside the idle one: %+v", startSlots)
	}
	startSequence := hosting.ReportSequence
	wait("heartbeat reports", func() (bool, error) {
		slots, e := local.WorkerPoolSlots(ctx, pool.ID)
		if e != nil {
			return false, e
		}
		current, found := sessionSlot(slots, resumed.Owner.SessionID)
		return found && current.ReportSequence >= startSequence+3, nil
	})
	presence, err := taskAgentPresence(ctx, remote, pool.Project)
	if err != nil {
		t.Fatal(err)
	}
	args, _ := json.Marshal(map[string]string{"id": task.ID, "body": "follow-up comment"})
	result, commentErr := client.CallTaskTool(ctx, pool.Project, first.ConversationID, resumed.Owner, "task_comment", args)
	detail, err = remote.Task(ctx, pool.Project, task.ID)
	if err != nil || detail.Task.Status != wantStatus {
		t.Fatalf("task status changed: %+v %v", detail, err)
	}
	if commentErr != nil || result.IsError {
		t.Fatalf("resumed comment failed: owner=%+v presence=%+v result=%+v error=%v", resumed.Owner, presence, result, commentErr)
	}
	found := false
	for _, entry := range presence {
		if entry.Origin == resumed.Owner && entry.Busy {
			found = true
		}
	}
	if !found {
		t.Fatal(fmt.Sprintf("active resumed instance not advertised: owner=%+v presence=%+v", resumed.Owner, presence))
	}
	if question != nil {
		if _, err := remote.AskTaskQuestion(ctx, pool.Project, task.ID, "Which merge target?", nil, &resumed.Owner); err != nil {
			t.Fatal(err)
		}
	}
	close(followRelease)
	followReleased = true
	var lastPresence []storage.AgentPresence
	defer func() {
		if t.Failed() {
			t.Logf("last idle presence: %+v", lastPresence)
		}
	}()
	wait("follow-up idle", func() (bool, error) {
		entries, err := taskAgentPresence(ctx, remote, pool.Project)
		if err != nil {
			return false, err
		}
		lastPresence = entries
		// The resumed task agent leaves the slot, which offers a new session.
		slots, err := local.WorkerPoolSlots(ctx, pool.ID)
		if err != nil || len(slots) != 1 || slots[0].RunID != "" || slots[0].Owner.SessionID == resumed.Owner.SessionID {
			return false, err
		}
		for _, entry := range entries {
			if entry.Origin == slots[0].Owner && !entry.Busy && entry.AutoAssign && entry.State == "idle" {
				return true, nil
			}
		}
		return false, nil
	})
	if interruption != "" && !questionMode {
		followRelease = make(chan struct{})
		followReleased = false
		dropResume.Store(true)
		if err := client.Enqueue(ctx, pool.Project, first.ConversationID, uuid.NewString(), conversation.Command{Kind: "prompt", Text: "another follow up"}); err != nil {
			t.Fatal(err)
		}
		select {
		case <-dropped:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		stop()
		select {
		case <-done:
			poolStopped = true
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		dropPresence.Store(false)
		saved, err := local.WorkerRun(ctx, first.ID)
		if err != nil || saved.PendingInstanceID == "" {
			t.Fatalf("did not interrupt before activation: %+v %v", saved, err)
		}
		thread, err := remote.Conversation(ctx, pool.Project, first.ConversationID)
		if err != nil || thread.Owner.InstanceID != saved.PendingInstanceID {
			t.Fatalf("gateway did not commit resumed owner: %+v %v", thread, err)
		}
		if interruption == "before_slot_adoption" {
			if err := local.ActivateWorkerInstance(ctx, saved.ID, saved.PendingInstanceID); err != nil {
				t.Fatal(err)
			}
		}
		poolCtx, stop = context.WithCancel(ctx)
		defer stop()
		done = make(chan error, 1)
		poolStopped = false
		go func() {
			done <- RunPool(poolCtx, PoolConfig{Store: local, Client: client, resolvePresenceCheckout: resolveAdhocPoolCheckout, PoolID: pool.ID, Open: open, PollInterval: 10 * time.Millisecond, HeartbeatInterval: time.Second})
		}()
		wait("recovered provider", func() (bool, error) { return len(opened) > 0, nil })
		recovered := <-opened
		if !<-openPresence {
			t.Fatal("recovered owner not advertised before provider open")
		}
		<-sessions
		result, err := client.CallTaskTool(ctx, pool.Project, first.ConversationID, recovered.Owner, "task_comment", args)
		for len(conflicts) > 0 {
			t.Logf("conflict during recovery: %s", <-conflicts)
		}
		if err != nil || result.IsError {
			t.Fatalf("recovered comment failed: %+v %v", result, err)
		}
	}
}

func TestEnrolledStaleRegistrationAfterConversationResumeReturnsConflict(t *testing.T) {
	ctx := t.Context()
	remote, err := openWorkerFixture(ctx, filepath.Join(t.TempDir(), "remote.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer remote.Close()
	if err = remote.InsertProject(ctx, storage.Project{Ident: "fixture", ChannelName: "fixture", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	gateway, err := server.NewHandler(remote, "fixture-key")
	if err != nil {
		t.Fatal(err)
	}
	defer gateway.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	machine := uuid.NewString()
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gateway.ServeHTTP(w, r.WithContext(auth.WithEnrolledMachine(r.Context(), machine)))
	}))
	defer host.Close()
	conflicts := make(chan string, 4)
	client, err := gatewayclient.New(host.URL, "fixture-key", &http.Client{Transport: enrolledFixtureTransport{base: http.DefaultTransport, conflicts: conflicts}})
	if err != nil {
		t.Fatal(err)
	}
	osName := runtime.GOOS
	if osName == "darwin" {
		osName = "macos"
	}
	owner := agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "codex", OS: osName}
	target := storage.TargetRegistration{Origin: owner, Generation: owner.InstanceID}
	if _, err = client.RegisterTarget(ctx, "fixture", target); err != nil {
		t.Fatal(err)
	}
	task, err := remote.InsertTask(ctx, storage.TaskInsert{Project: "fixture", Title: "fixture", Reporter: "test"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = remote.TransitionTask(ctx, "fixture", task.ID, "in_progress", &owner); err != nil {
		t.Fatal(err)
	}
	thread, err := remote.CreateConversation(ctx, "fixture", task.ID, &owner)
	if err != nil {
		t.Fatal(err)
	}
	next := owner
	next.InstanceID = uuid.NewString()
	run := storage.WorkerRun{Project: "fixture", ConversationID: thread.ID, Owner: owner, ThreadGeneration: 1}
	if err = client.Resume(ctx, run, next); err != nil {
		t.Fatal(err)
	}
	_, err = client.RegisterTarget(ctx, "fixture", target)
	var httpErr *gatewayclient.HTTPError
	if !errors.As(err, &httpErr) || httpErr.Status != http.StatusConflict || httpErr.Code != "agent_instance_retired" {
		t.Fatalf("late old registration err=%v", err)
	}
	select {
	case trace := <-conflicts:
		t.Logf("controlled stale-registration result: %s", trace)
	default:
		t.Fatal("missing conflict trace")
	}
}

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
	followUpDeadline := make(chan time.Time, 1)
	go func() {
		done <- runPool(poolCtx, PoolConfig{Store: local, Client: client, resolvePresenceCheckout: resolveAdhocPoolCheckout, PoolID: pool.ID, Open: open, PollInterval: 10 * time.Millisecond, HeartbeatInterval: 20 * time.Millisecond, followUpDeadline: followUpDeadline}, func() time.Time { return retryTime })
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
		presence, err := taskAgentPresence(ctx, remote, pool.Project)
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
	followUpDeadline <- retryTime
	wait("idle follow-up capacity release", func() (bool, error) {
		return slotOffersNewSession(ctx, local, remote, pool, resumed.Owner.SessionID)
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
		idle, err := slotOffersNewSession(ctx, local, remote, pool, resumed.Owner.SessionID)
		if err != nil {
			t.Fatal(err)
		}
		if !idle {
			presence, _ := taskAgentPresence(ctx, remote, pool.Project)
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
		presence, presenceErr := taskAgentPresence(diagnostic, remote, pool.Project)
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
		done <- runPool(poolCtx, PoolConfig{Store: local, Client: client, resolvePresenceCheckout: resolveAdhocPoolCheckout, PoolID: pool.ID, Open: open, StreamAssignments: streamed, PollInterval: 10 * time.Millisecond, HeartbeatInterval: 20 * time.Millisecond}, func() time.Time { return time.Unix(0, retryNanos.Load()) })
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
		p, e := taskAgentPresence(ctx, remote, pool.Project)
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
		released, e := slotOffersNewSession(ctx, local, remote, pool, firstFailure.Owner.SessionID)
		return e == nil && released
	})
	retryNanos.Add(int64(2 * time.Second))
	wait("follow-up retry after backoff", func() bool { return followUpAttempts.Load() >= 2 })
	secondFailure := <-failedRuns
	second, err := remote.InsertTask(ctx, storage.TaskInsert{Project: pool.Project, Title: "second", Reporter: "test"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	wait("idle presence", func() bool {
		released, e := slotOffersNewSession(ctx, local, remote, pool, secondFailure.Owner.SessionID)
		return e == nil && released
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
		presence, presenceErr := taskAgentPresence(diagnostic, remote, pool.Project)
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

func TestNativeDeliveryUsesOneAdoptionPromptAndDeliversReminderAfterTurn(t *testing.T) {
	remote, local, client, host, pool, slot := poolRegistrationFixture(t, t.Context(), "", false, http.DefaultTransport)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	defer remote.Close()
	defer local.Close()
	defer host.Close()
	defer host.Config.Handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	for _, id := range []string{"notifier", "reminder"} {
		if err := remote.SetPluginEnabled(ctx, id, false); err != nil {
			t.Fatal(err)
		}
	}
	runtime, err := server.NewGatewayFISM(remote, 7, 7)
	if err != nil {
		t.Fatal(err)
	}
	routerCtx, stopRouter := context.WithCancel(ctx)
	routerDone := make(chan error, 1)
	ready := make(chan struct{})
	go func() { routerDone <- runtime.Run(routerCtx, ready) }()
	defer func() {
		stopRouter()
		select {
		case err := <-routerDone:
			if err != nil {
				t.Errorf("native delivery runtime shutdown: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("native delivery runtime did not stop")
		}
	}()
	opened := make(chan storage.WorkerRun, 1)
	maintained := make(chan storage.WorkerRun, 2)
	sessions := make(chan *poolFixtureSession, 1)
	release := make(chan struct{})
	open := func(openCtx context.Context, run storage.WorkerRun, sink conversation.Sink) (providers.Session, error) {
		if err := sink(openCtx, conversation.Event{Kind: "session_ready", SessionID: "pool-native"}); err != nil {
			return nil, err
		}
		session := &poolFixtureSession{done: make(chan struct{}), sink: sink, started: make(chan string, 2), release: release}
		opened <- run
		sessions <- session
		return session, nil
	}
	poolCtx, stopPool := context.WithCancel(ctx)
	poolDone := make(chan error, 1)
	go func() {
		poolDone <- RunPool(poolCtx, PoolConfig{Store: local, Client: client, resolvePresenceCheckout: resolveAdhocPoolCheckout, PoolID: pool.ID, Open: open, PollInterval: 10 * time.Millisecond, HeartbeatInterval: 20 * time.Millisecond,
			Maintenance: func(_ context.Context, run storage.WorkerRun) error { maintained <- run; return nil }})
	}()
	defer func() {
		stopPool()
		select {
		case err := <-poolDone:
			if err != nil {
				t.Errorf("native delivery pool shutdown: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("native delivery pool did not stop")
		}
	}()
	wait := func(label string, condition func() (bool, error)) {
		t.Helper()
		for {
			ready, err := condition()
			if err != nil {
				t.Fatalf("%s: %v", label, err)
			}
			if ready {
				return
			}
			select {
			case <-ctx.Done():
				t.Fatalf("timed out waiting for %s", label)
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	wait("pool source advertisement", func() (bool, error) {
		agents, err := taskAgentPresence(ctx, remote, pool.Project)
		return len(agents) == 1 && agents[0].Origin == slot.Owner && agents[0].AutoAssign, err
	})
	// Evaluate the ordinary idle window without sleeping or starting work yet.
	if err := remote.ReconcilePresence(ctx, time.Now().Add(31*time.Second)); err != nil {
		t.Fatal(err)
	}
	task, err := remote.InsertTask(ctx, storage.TaskInsert{Project: pool.Project, Title: "Native notification target", Reporter: "fixture"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := remote.AcceptObservation(ctx, runtime.Registry(), fism.EmitRequest{ID: "clock.tick", Version: 1, Source: "clock", Payload: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	var run storage.WorkerRun
	select {
	case run = <-opened:
	case <-ctx.Done():
		t.Fatal("native assignment was not opened")
	}
	select {
	case maintainedRun := <-maintained:
		if maintainedRun.ID != run.ID {
			t.Fatalf("maintenance run=%s, opened run=%s", maintainedRun.ID, run.ID)
		}
	case <-ctx.Done():
		t.Fatal("pool assignment did not invoke worktree maintenance")
	}
	session := <-sessions
	select {
	case <-session.started:
	case <-ctx.Done():
		t.Fatal("initial assignment prompt did not start")
	}
	wait("current resumed native receiver", func() (bool, error) {
		agents, err := taskAgentPresence(ctx, remote, pool.Project)
		if err != nil {
			return false, err
		}
		for _, agent := range agents {
			if agent.Origin == run.Owner && agent.State != "gone" && agent.Busy {
				return true, nil
			}
		}
		return false, nil
	})
	var assigned fism.Event
	wait("captured assignment delivery result", func() (bool, error) {
		events, err := remote.RouterEvents(ctx, 0, 200)
		if err != nil {
			return false, err
		}
		for _, event := range events {
			if event.ID == controllers.NotifyEventID && event.Source == "plugin:assignment" {
				assigned = event
			}
		}
		for _, event := range events {
			if event.ID == controllers.NotifyResultEventID && event.Correlation != nil && *event.Correlation == assigned.UID {
				var result map[string]string
				if err := json.Unmarshal(event.Payload, &result); err != nil {
					return false, err
				}
				if result["status"] != "delivered" || event.Source != pool.ID+"/"+slot.ID {
					t.Fatalf("assignment result lost captured authority/effect: %+v %s", event, event.Payload)
				}
				return true, nil
			}
		}
		return false, nil
	})
	commands, err := remote.ConversationCommands(ctx, pool.Project, run.ConversationID, 0, 100)
	if err != nil || len(commands) != 1 || session.promptCount.Load() != 1 {
		t.Fatalf("notification duplicated adoption prompt: %+v %v", commands, err)
	}
	detail, err := remote.Task(ctx, pool.Project, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(map[string]any{
		"target": run.Owner.SessionID, "project": pool.Project, "mode": "assigned", "require_idle": true, "reminder": true,
		"receiver": map[string]string{"session_id": run.Owner.SessionID, "instance_id": run.Owner.InstanceID, "generation": run.Owner.InstanceID, "project": pool.Project},
		"heading":  "Task update requested", "instructions": "Post a progress update without changing task ownership.",
		"event": map[string]any{"kind": "task_created", "task": detail.Task, "comment": nil, "origin": nil},
	})
	if err != nil {
		t.Fatal(err)
	}
	uid := uuid.NewString()
	request := fism.EmitRequest{UID: uid, ID: controllers.NotifyEventID, Version: 1, Source: "plugin:reminder", Payload: payload}
	reminder, err := remote.AcceptObservation(ctx, runtime.Registry(), request)
	if err != nil || !reminder.Stored {
		t.Fatalf("reminder admission: %+v %v", reminder, err)
	}
	wait("busy provider turn postpones reminder", func() (bool, error) {
		pending, err := remote.PendingNotifications(ctx, 0, 200)
		for _, notice := range pending {
			if notice.Event.UID == reminder.Event.UID {
				return true, err
			}
		}
		return false, err

	})
	commands, err = remote.ConversationCommands(ctx, pool.Project, run.ConversationID, 0, 100)
	if err != nil || len(commands) != 1 {
		t.Fatalf("reminder interrupted a provider turn: %+v %v", commands, err)
	}
	close(release)
	var notificationText string
	for notificationText == "" {
		select {
		case text := <-session.started:
			if strings.Contains(text, "Post a progress update") {
				notificationText = text
				if !strings.Contains(text, "[amux notification]") || !strings.Contains(text, task.ID) {
					t.Fatalf("native reminder omitted context: %s", text)
				}
			}
		case <-ctx.Done():
			t.Fatal("owned-task Busy blocked the idle provider's reminder")
		}
	}

	wait("reminder result", func() (bool, error) {
		events, err := remote.RouterEvents(ctx, 0, 200)
		if err != nil {
			return false, err
		}
		for _, event := range events {
			if event.ID == controllers.NotifyResultEventID && event.Correlation != nil && *event.Correlation == uid {
				var result map[string]string
				if err := json.Unmarshal(event.Payload, &result); err != nil {
					return false, err
				}
				if result["status"] != "delivered" || event.Source != pool.ID+"/"+slot.ID {
					t.Fatalf("reminder result authority: %+v %s", event, event.Payload)
				}
				return true, nil
			}
		}
		return false, nil
	})
	if replay, err := remote.AcceptObservation(ctx, runtime.Registry(), request); err != nil || !replay.Replayed {
		t.Fatalf("notification replay: %+v %v", replay, err)
	}
	commands, err = remote.ConversationCommands(ctx, pool.Project, run.ConversationID, 0, 100)
	matches := 0
	for _, command := range commands {
		if command.ID == uid {
			matches++
			if command.Command.Text != notificationText {
				t.Fatalf("reminder command content changed: %+v", command)
			}
		}
	}
	if err != nil || matches != 1 {
		t.Fatalf("replay duplicated reminder intent: %+v %v", commands, err)
	}

	wait("notification appears once in the durable transcript", func() (bool, error) {
		events, err := remote.ConversationEvents(ctx, pool.Project, run.ConversationID, 0, 100)
		if err != nil {
			return false, err
		}
		notices := 0
		for _, event := range events {
			if event.Event.Kind == "user_message" && event.Event.MessageID == uid {
				notices++
				if event.Event.Text != notificationText {
					t.Fatalf("notification transcript content changed: %+v", event)
				}
			}
		}
		if notices > 1 {
			t.Fatalf("transcript has %d copies of the notification", notices)
		}
		return notices == 1, nil
	})
	current, err := remote.Task(ctx, pool.Project, task.ID)
	if err != nil || current.Task.Status != "in_progress" || current.Task.OwnerOrigin == nil || *current.Task.OwnerOrigin != run.Owner {
		t.Fatalf("notification changed task ownership: %+v %v", current, err)
	}
}

func TestPoolFixturePromptCancelsWhenStartNotificationIsFull(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	session := &poolFixtureSession{started: make(chan string, 1), done: make(chan struct{}), release: make(chan struct{})}
	session.started <- "already queued"
	result := make(chan error, 1)
	go func() { _, err := session.Prompt(ctx, "new prompt"); result <- err }()
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("prompt returned %v", err)
		}
	case <-time.After(time.Second):
		<-session.started
		<-result
		t.Fatal("prompt blocked on its full notification channel after cancellation")
	}
}

// poolFixtureWait bounds worker tests that wait for multiple SQLite-backed
// transitions. Loaded Windows CI runners have exceeded the old 20-second budget.
const poolFixtureWait = 2 * time.Minute

func TestRunPoolCarriesSelectedGoalThroughAllocationAndSavedNativeRun(t *testing.T) {
	remote, local, client, host, base, _ := poolRegistrationFixture(t, t.Context(), "", false, http.DefaultTransport)
	ctx, cancel := context.WithTimeout(t.Context(), poolFixtureWait)
	defer cancel()
	defer remote.Close()
	defer local.Close()
	defer host.Close()
	goal, other := "release", "other"
	config := *base
	config.ID, config.Goal = uuid.NewString(), &goal
	pool, err := local.CreateWorkerPool(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	wrong, err := remote.InsertTask(ctx, storage.TaskInsert{Project: pool.Project, Title: "Earlier different queue", Reporter: "fixture", Goal: &other}, nil)
	if err != nil {
		t.Fatal(err)
	}
	right, err := remote.InsertTask(ctx, storage.TaskInsert{Project: pool.Project, Title: "Selected queue", Reporter: "fixture", Goal: &goal}, nil)
	if err != nil {
		t.Fatal(err)
	}
	opened := make(chan storage.WorkerRun, 2)
	sessions := make(chan *poolFixtureSession, 2)
	release := make(chan struct{})
	open := func(openCtx context.Context, run storage.WorkerRun, sink conversation.Sink) (providers.Session, error) {
		opened <- run
		if err := sink(openCtx, conversation.Event{Kind: "session_ready", SessionID: "selected-goal-native"}); err != nil {
			return nil, err
		}
		session := &poolFixtureSession{done: make(chan struct{}), sink: sink, started: make(chan string, 1), release: release}
		sessions <- session
		return session, nil
	}
	poolCtx, stopPool := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		defer close(done)
		done <- RunPool(poolCtx, PoolConfig{Store: local, Client: client, resolvePresenceCheckout: resolveAdhocPoolCheckout, PoolID: pool.ID, Open: open, PollInterval: 10 * time.Millisecond, HeartbeatInterval: 20 * time.Millisecond})
	}()
	defer func() {
		stopPool()
		select {
		case <-done:
		case <-time.After(poolFixtureWait):
			t.Error("goal pool did not stop")
		}
	}()
	for {
		agents, err := taskAgentPresence(ctx, remote, pool.Project)
		if err != nil {
			t.Fatal(err)
		}
		if len(agents) == 1 && agents[0].Goal != nil && *agents[0].Goal == goal && agents[0].AutoAssign && !agents[0].Busy {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("pool stopped before advertising scope: %v", err)
		case <-ctx.Done():
			t.Fatal("selected goal was not advertised")
		case <-time.After(10 * time.Millisecond):
		}
	}
	if err := remote.ReconcileAssignments(ctx, time.Now().Add(31*time.Second)); err != nil {
		t.Fatal(err)
	}
	var run storage.WorkerRun
	select {
	case run = <-opened:
	case <-ctx.Done():
		t.Fatal("selected queue did not start a native run")
	}
	if run.Goal == nil || *run.Goal != goal {
		t.Fatalf("provider lost selected queue: %+v", run)
	}
	var session *poolFixtureSession
	select {
	case session = <-sessions:
	case <-ctx.Done():
		t.Fatal("native session was not created")
	}
	select {
	case <-session.started:
	case <-ctx.Done():
		t.Fatal("initial prompt was not executed")
	}
	saved, err := local.WorkerRun(ctx, run.ID)
	if err != nil || saved.Goal == nil || *saved.Goal != goal {
		t.Fatalf("saved recovery scope: %+v %v", saved, err)
	}
	selected, err := remote.Task(ctx, pool.Project, right.ID)
	if err != nil || selected.Task.OwnerOrigin == nil || selected.Task.Status != "in_progress" {
		t.Fatalf("selected allocation: %+v %v", selected, err)
	}
	skipped, err := remote.Task(ctx, pool.Project, wrong.ID)
	if err != nil || skipped.Task.OwnerOrigin != nil || skipped.Task.Status != "todo" {
		t.Fatalf("other queue was claimed: %+v %v", skipped, err)
	}
	commands, err := remote.ConversationCommands(ctx, pool.Project, run.ConversationID, 0, 100)
	if err != nil || len(commands) != 1 || commands[0].Command.Kind != "prompt" || session.promptCount.Load() != 1 {
		t.Fatalf("assignment duplicated initial intent: %+v %v", commands, err)
	}
	stopPool()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("selected pool failed to stop before resume")
	}
	poolCtx, stopPool = context.WithCancel(ctx)
	defer stopPool()
	done = make(chan error, 1)
	go func() {
		defer close(done)
		done <- RunPool(poolCtx, PoolConfig{Store: local, Client: client, resolvePresenceCheckout: resolveAdhocPoolCheckout, PoolID: pool.ID, Open: open, PollInterval: 10 * time.Millisecond, HeartbeatInterval: 20 * time.Millisecond})
	}()
	select {
	case resumed := <-opened:
		if resumed.ID != run.ID || resumed.Goal == nil || *resumed.Goal != goal || resumed.NativeSessionID != "selected-goal-native" {
			t.Fatalf("native reconnect lost durable goal/session: %+v", resumed)
		}
	case err := <-done:
		t.Fatalf("pool stopped before native resume: %v", err)
	case <-ctx.Done():
		t.Fatal("selected pool failed to resume its saved run")
	}
}

func TestRunPoolIsolatesFailedSlot(t *testing.T) {
	setupCtx := t.Context()
	remote, local, client, host, base, _ := poolRegistrationFixture(t, setupCtx, "", false, http.DefaultTransport)
	config := *base
	config.ID = uuid.NewString()
	pool, err := local.CreateWorkerPool(setupCtx, config)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = local.AddWorkerPoolSlot(setupCtx, pool.ID); err != nil {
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
	ctx, cancel := context.WithTimeout(t.Context(), poolFixtureWait)
	defer cancel()
	started := make(chan string, 2)
	release := make(chan struct{})
	var healthy atomic.Pointer[poolFixtureSession]
	var failedOpens, healthyOpens atomic.Int32
	open := func(openCtx context.Context, run storage.WorkerRun, sink conversation.Sink) (providers.Session, error) {
		if run.Owner.SessionID == slots[1].Owner.SessionID {
			failedOpens.Add(1)
			return nil, errors.New("fixture provider failed")
		}
		healthyOpens.Add(1)
		if err := sink(openCtx, conversation.Event{Kind: "session_ready", SessionID: "pool-native"}); err != nil {
			return nil, err
		}
		session := &poolFixtureSession{done: make(chan struct{}), sink: sink, started: started, release: release}
		healthy.Store(session)
		return session, nil
	}
	poolCtx, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan error, 1)
	go func() {
		done <- RunPool(poolCtx, PoolConfig{Store: local, Client: client, resolvePresenceCheckout: resolveAdhocPoolCheckout, PoolID: pool.ID, Open: open, PollInterval: 10 * time.Millisecond, HeartbeatInterval: 20 * time.Millisecond})
	}()
	wait := func(label string, check func() (bool, error)) {
		t.Helper()
		for {
			ok, err := check()
			if err != nil {
				t.Fatalf("%s: %v", label, err)
			}
			if ok {
				return
			}
			select {
			case err := <-done:
				t.Fatalf("pool stopped during %s: %v", label, err)
			case <-ctx.Done():
				t.Fatalf("timed out waiting for %s", label)
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("pool stopped before the healthy prompt started: %v", err)
	case <-ctx.Done():
		t.Fatal("healthy prompt did not start")
	}
	// The failed run is started again on its own slot while its sibling works.
	wait("failed run retry", func() (bool, error) { return failedOpens.Load() >= 2, nil })
	interrupted := healthy.Load().closeOnce.Load()
	busyDuring, idleDuring, err := poolSlotCounts(ctx, local, pool.ID)
	if err != nil {
		t.Fatal(err)
	}
	close(release)
	wait("healthy turn", func() (bool, error) {
		conversations, err := remote.TaskConversations(ctx, pool.Project, tasks[0].ID, "", 10)
		if err != nil || len(conversations) != 1 {
			return false, err
		}
		events, err := remote.ConversationEvents(ctx, pool.Project, conversations[0].ID, 0, 100)
		for _, event := range events {
			if event.Event.Kind == "turn_completed" {
				return true, err
			}
		}
		return false, err
	})
	review := "Review completed work"
	detail, err := remote.Task(ctx, pool.Project, tasks[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = remote.UpdateTaskWorkflow(ctx, pool.Project, tasks[0].ID, storage.TaskWorkflowUpdate{Status: "user_review", ReviewAction: &review, Changeset: json.RawMessage("null")}, detail.Task.OwnerOrigin); err != nil {
		t.Fatal(err)
	}
	wait("healthy slot removal", func() (bool, error) {
		busy, idle, err := poolSlotCounts(ctx, local, pool.ID)
		return busy == 1 && idle == 1, err
	})
	remaining, err := local.WorkerPoolSlots(ctx, pool.ID)
	if err != nil {
		t.Fatal(err)
	}
	failing, failingKept := sessionSlot(remaining, slots[1].Owner.SessionID)
	failedTask, err := remote.Task(ctx, pool.Project, tasks[1].ID)
	if err != nil {
		t.Fatal(err)
	}
	stop()
	var poolErr error
	select {
	case poolErr = <-done:
	case <-time.After(poolFixtureWait):
		t.Fatal("pool did not stop")
	}
	tests := []struct {
		name string
		got  any
		want any
	}{
		{name: "healthy run opens once", got: healthyOpens.Load(), want: int32(1)},
		{name: "healthy run is not interrupted by the failure", got: interrupted, want: false},
		{name: "both runs keep their slots beside an idle one", got: [2]int{busyDuring, idleDuring}, want: [2]int{2, 1}},
		{name: "failed run keeps its slot", got: failingKept && failing.RunID != "", want: true},
		{name: "failed task stays with its agent", got: failedTask.Task.Status == "in_progress" && failedTask.Task.OwnerOrigin != nil && failedTask.Task.OwnerOrigin.SessionID == slots[1].Owner.SessionID, want: true},
		{name: "pool does not report the run failure", got: poolErr, want: error(nil)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.got != tt.want {
				t.Errorf("%s\n Recv: %#v\n Want %#v", tt.name, tt.got, tt.want)
			}
		})
	}
}

func TestPoolReassignedTaskResumesExistingNativeSession(t *testing.T) {
	tests := []struct {
		name       string
		repository bool
		realGit    bool
	}{
		{name: "adhoc", repository: false},
		{name: "repository pending work", repository: true},
		{name: "real Git pending work", repository: true, realGit: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.realGit && os.Getenv("AMUX_INTEGRATION") != "1" {
				t.Skip("set AMUX_INTEGRATION=1 to exercise real Git")
			}
			testPoolReassignedTaskResumesExistingNativeSession(t, tt.repository, tt.realGit)
		})
	}
}

func testPoolReassignedTaskResumesExistingNativeSession(t *testing.T, repository, realGit bool) {
	t.Helper()
	setupCtx := t.Context()
	remoteName := ""
	if repository {
		remoteName = "github.com/example/native-pool"
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
	}
	remote, local, client, host, pool, _ := poolRegistrationFixture(t, setupCtx, remoteName, realGit, http.DefaultTransport)
	defer remote.Close()
	defer local.Close()
	defer host.Close()
	defer host.Config.Handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	if realGit {
		origin := t.TempDir()
		runGit(t, origin, "init", "--bare", "--initial-branch=main")
		runGit(t, pool.Directory, "symbolic-ref", "HEAD", "refs/heads/main")
		runGit(t, pool.Directory, "config", "url."+filepath.ToSlash(origin)+".insteadOf", "git@github.com:example/native-pool.git")
		if err := os.WriteFile(filepath.Join(pool.Directory, "marker"), []byte("initial\n"), 0600); err != nil {
			t.Fatal(err)
		}
		runGit(t, pool.Directory, "add", "marker")
		runGit(t, pool.Directory, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "-m", "base")
		runGit(t, pool.Directory, "push", "origin", "main")
	}
	var checkouts taskCheckoutOps
	var resolve presenceCheckoutResolver
	isManaged := realManagedCheckout
	if !realGit {
		resolve = fixturePresenceCheckout(remoteName)
		if repository {
			fixture := newWorkerCheckoutFixture(t, map[string]string{"marker": "initial\n"}, map[string]bool{pool.Directory: false})
			checkouts, isManaged = fixture.ops(), fixture.isManaged
		}
	}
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
	timeout := 30 * time.Second
	if realGit {
		// The initial checkout and resumed checkout both invoke Git on Windows.
		timeout = 90 * time.Second
	}
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	poolCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		defer close(done)
		done <- RunPool(poolCtx, PoolConfig{Store: local, Client: client, PoolID: pool.ID, taskCheckouts: checkouts, resolvePresenceCheckout: resolve, Open: open, PollInterval: 10 * time.Millisecond, HeartbeatInterval: 20 * time.Millisecond})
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
	wait("presence", func() (bool, error) { p, err := taskAgentPresence(ctx, remote, pool.Project); return len(p) > 0, err })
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
	if repository {
		if filepath.Base(first.Directory) != task.ID || !isManaged(ctx, first.Directory) {
			t.Fatalf("first provider checkout: %s", first.Directory)
		}
		if err := os.WriteFile(filepath.Join(first.Directory, "marker"), []byte("pending same-session work\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := client.ResumeTask(ctx, pool.Project, task.ID); err != nil {
		t.Fatal(err)
	}
	wait("idle owner", func() (bool, error) {
		p, err := taskAgentPresence(ctx, remote, pool.Project)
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
	wait("reassigned provider", func() (bool, error) {
		if len(opened) > 0 {
			return true, nil
		}
		if repository {
			detail, err := remote.Task(ctx, pool.Project, task.ID)
			if err != nil {
				return false, err
			}
			if detail.Task.CheckoutBlock != nil {
				if detail.Task.OwnerOrigin == nil || detail.Task.OwnerOrigin.SessionID != first.Owner.SessionID {
					return false, fmt.Errorf("blocked assignment changed session owner: %+v", detail.Task.OwnerOrigin)
				}
				thread, err := client.Conversation(ctx, pool.Project, first.ConversationID)
				if err != nil || thread == nil || thread.NativeSessionID != "pool-native" {
					return false, fmt.Errorf("blocked assignment lost native session: %+v %v", thread, err)
				}
				body, err := os.ReadFile(filepath.Join(first.Directory, "marker"))
				if err != nil || string(body) != "pending same-session work\n" {
					return false, fmt.Errorf("blocked checkout changed pending file: %q %v", body, err)
				}
				return false, fmt.Errorf("provider blocked before open: %s", *detail.Task.CheckoutBlock)
			}
		}
		return false, nil
	})
	second := <-opened
	secondSession := <-sessions
	if repository {
		body, err := os.ReadFile(filepath.Join(second.Directory, "marker"))
		if second.Directory != first.Directory || err != nil || string(body) != "pending same-session work\n" {
			t.Fatalf("resumed checkout %s: %q %v", second.Directory, body, err)
		}
		if other, err := worktrees.New(second.Directory).LockCheckout(); err == nil {
			other.Close()
			t.Fatal("provider opened without checkout lease")
		}
	}
	if second.ID == first.ID || second.ConversationID != first.ConversationID || second.NativeSessionID != "pool-native" || second.Owner.SessionID != first.Owner.SessionID {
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

func TestRunPoolRejectsChangedCheckoutWithoutLosingActiveWork(t *testing.T) {
	realGit := os.Getenv("AMUX_INTEGRATION") == "1"
	remote, local, client, host, pool, slot := poolRegistrationFixture(t, t.Context(), "github.com/example/native-pool", realGit, http.DefaultTransport)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	defer remote.Close()
	defer local.Close()
	defer host.Close()
	task, err := remote.InsertTask(ctx, storage.TaskInsert{Project: pool.Project, Title: "Saved active work", Reporter: "fixture"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := remote.TransitionTask(ctx, pool.Project, task.ID, "in_progress", &slot.Owner); err != nil {
		t.Fatal(err)
	}
	conv, err := remote.CreateConversation(ctx, pool.Project, task.ID, &slot.Owner)
	if err != nil {
		t.Fatal(err)
	}
	run := storage.WorkerRun{ID: uuid.NewString(), Server: host.URL, Project: pool.Project, ConversationID: conv.ID, Directory: pool.Directory, Owner: slot.Owner}
	if err := local.AttachWorkerPoolRun(ctx, pool.ID, slot.ID, run); err != nil {
		t.Fatal(err)
	}
	before, err := local.WorkerRun(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	config := PoolConfig{Store: local, Client: client, PoolID: pool.ID, ClientRun: uuid.NewString()}
	if !realGit {
		config.resolvePresenceCheckout = fixturePresenceCheckout(poolFixtureUpstream)
	}
	if err := poolPresence(ctx, config, *pool, slot, true); err != nil {
		t.Fatal(err)
	}
	registered, err := remote.Targets(ctx, pool.Project, time.Now())
	if err != nil || len(registered) != 1 {
		t.Fatalf("initial routing lease: %+v %v", registered, err)
	}
	// A checkout can change while the worker is offline. Resuming its journal
	// must validate local identity before starting a provider on that checkout.
	if realGit {
		runGit(t, pool.Directory, "remote", "set-url", "origin", "git@github.com:example/replacement.git")
	} else {
		config.resolvePresenceCheckout = fixturePresenceCheckout("github.com/example/replacement")
	}
	var opened atomic.Int32
	config.Open = func(context.Context, storage.WorkerRun, conversation.Sink) (providers.Session, error) {
		opened.Add(1)
		return nil, errors.New("unexpected provider launch")
	}
	err = RunPool(ctx, config)
	var response *gatewayclient.HTTPError
	if !errors.As(err, &response) || response.Status != http.StatusConflict || opened.Load() != 0 {
		t.Fatalf("changed checkout: error=%v opened=%d", err, opened.Load())
	}
	after, err := local.WorkerRun(ctx, run.ID)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("registration rejection changed recovery journal: before=%+v after=%+v error=%v", before, after, err)
	}
	detail, err := remote.Task(ctx, pool.Project, task.ID)
	if err != nil || detail.Task.Status != "in_progress" || detail.Task.OwnerOrigin == nil || *detail.Task.OwnerOrigin != slot.Owner {
		t.Fatalf("registration rejection released active work: %+v %v", detail, err)
	}
	if agents, err := taskAgentPresence(ctx, remote, pool.Project); err != nil || len(agents) != 1 || agents[0].State != "gone" {
		t.Fatalf("failed resume left stale availability: %+v %v", agents, err)
	}
	if targets, err := remote.Targets(ctx, pool.Project, time.Now()); err != nil || len(targets) != 1 || !reflect.DeepEqual(targets, registered) {
		t.Fatalf("wrong checkout renewed manual routing lease: before=%+v after=%+v error=%v", registered, targets, err)
	}
}

func TestPoolMachineSummaryKeepsOneHostAcrossSlotsAndShutdown(t *testing.T) {
	setupCtx := t.Context()
	osName, hostname := poolMachineMetadata()
	if hostname == nil {
		t.Skip("host has no valid hostname for machine deduplication")
	}
	remote, local, client, host, first, firstSlot := poolRegistrationFixture(t, setupCtx, "", false, http.DefaultTransport)
	defer remote.Close()
	defer local.Close()
	defer host.Close()
	secondConfig := *first
	secondConfig.ID = uuid.NewString()
	second, err := local.CreateWorkerPool(setupCtx, secondConfig)
	if err != nil {
		t.Fatal(err)
	}
	secondSlots, err := local.WorkerPoolSlots(setupCtx, second.ID)
	if err != nil || len(secondSlots) != 1 {
		t.Fatalf("second pool: %+v %v", secondSlots, err)
	}
	firstConfig := PoolConfig{Store: local, Client: client, PoolID: first.ID, ClientRun: uuid.NewString()}
	secondRuntime := PoolConfig{Store: local, Client: client, PoolID: second.ID, ClientRun: uuid.NewString()}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := poolPresence(ctx, firstConfig, *first, firstSlot, false); err != nil {
		t.Fatal(err)
	}
	if err := poolPresence(ctx, secondRuntime, *second, secondSlots[0], false); err != nil {
		t.Fatal(err)
	}
	summary, err := remote.PresenceSummary(ctx, time.Now())
	if err != nil || summary.Machines != 1 || summary.Agents != 2 || !reflect.DeepEqual(summary.OS, []string{osName}) {
		t.Fatalf("pool sources split one host: %+v %v", summary, err)
	}
	omitPoolSlot(firstConfig, *first, firstSlot)
	omitPoolSlot(secondRuntime, *second, secondSlots[0])
	summary, err = remote.PresenceSummary(ctx, time.Now())
	if err != nil || summary.Machines != 1 || summary.Agents != 0 || summary.Active != 0 || !reflect.DeepEqual(summary.OS, []string{osName}) {
		t.Fatalf("empty shutdown reports lost host identity: %+v %v", summary, err)
	}
}

type registrationTrace struct {
	path         string
	origin       agent.Origin
	registration struct {
		Generation      string  `json:"generation"`
		CanonicalRemote *string `json:"canonical_remote"`
		Hostname        *string `json:"hostname"`
	}
	report storage.PresenceReport
}

type loseRegistrationAck struct {
	base  http.RoundTripper
	calls atomic.Int32
	trace chan registrationTrace
}

func (t *loseRegistrationAck) RoundTrip(request *http.Request) (*http.Response, error) {
	trace := registrationTrace{path: request.URL.Path}
	trace.origin = agent.Origin{
		SessionID: request.Header.Get("X-Agent-Session-Id"), InstanceID: request.Header.Get("X-Agent-Instance-Id"),
		Provider: request.Header.Get("X-Agent-Provider"), OS: request.Header.Get("X-Agent-OS"),
	}
	if request.Method == http.MethodPost && (strings.HasSuffix(trace.path, "/task-targets") || strings.HasSuffix(trace.path, "/worker-presence")) {
		forward, body, err := captureRequestBody(request)
		if err != nil {
			return nil, err
		}
		if strings.HasSuffix(trace.path, "/task-targets") {
			err = json.Unmarshal(body, &trace.registration)
		} else if strings.HasSuffix(trace.path, "/worker-presence") {
			err = json.Unmarshal(body, &trace.report)
		}
		if err != nil {
			return nil, err
		}
		request = forward
	}
	t.trace <- trace
	response, err := t.base.RoundTrip(request)
	if err == nil && request.Method == http.MethodPost && strings.HasSuffix(trace.path, "/task-targets") && t.calls.Add(1) == 1 {
		response.Body.Close()
		return nil, errors.New("registration acknowledgement lost")
	}
	return response, err
}

func TestPoolPresenceRegistersAdHocAndMatchingRepositoryTargets(t *testing.T) {
	for _, test := range []struct {
		name      string
		withGit   bool
		canonical string
	}{
		{name: "ad hoc"},
		{name: "matching repository", withGit: true, canonical: "github.com/example/native-pool"},
	} {
		t.Run(test.name, func(t *testing.T) {
			remote, local, client, host, pool, slot := poolRegistrationFixture(t, t.Context(), test.canonical, test.withGit && os.Getenv("AMUX_INTEGRATION") == "1", nil)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			defer remote.Close()
			defer local.Close()
			defer host.Close()
			defer host.Config.Handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())

			config := PoolConfig{Store: local, Client: client, PoolID: pool.ID}
			if os.Getenv("AMUX_INTEGRATION") != "1" {
				config.resolvePresenceCheckout = fixturePresenceCheckout(test.canonical)
			}
			if err := poolPresence(ctx, config, *pool, slot, false); err != nil {
				t.Fatal(err)
			}
			targets, err := remote.Targets(ctx, pool.Project, time.Now().UTC())
			if err != nil || len(targets) != 1 {
				t.Fatalf("registered targets=%+v err=%v", targets, err)
			}
			if targets[0].Target.Origin != slot.Owner || targets[0].Target.Generation != slot.Owner.InstanceID {
				t.Fatalf("registered owner/generation=%+v, want owner=%+v generation=%s", targets[0].Target, slot.Owner, slot.Owner.InstanceID)
			}
			if targets[0].Hostname == nil || strings.TrimSpace(*targets[0].Hostname) == "" {
				t.Fatalf("registration omitted valid hostname: %+v", targets[0])
			}
			if test.canonical == "" && targets[0].CanonicalRemote != nil {
				t.Fatalf("ad hoc target invented a repository binding: %+v", targets[0])
			}
			if test.canonical != "" && (targets[0].CanonicalRemote == nil || *targets[0].CanonicalRemote != test.canonical) {
				t.Fatalf("target binding=%v, want %q", targets[0].CanonicalRemote, test.canonical)
			}
			presence, err := taskAgentPresence(ctx, remote, pool.Project)
			if err != nil || len(presence) != 1 || presence[0].AutoAssign != true {
				t.Fatalf("presence=%+v err=%v", presence, err)
			}
		})
	}
}

func TestPoolPresenceRejectsWrongLocalRepositoryBeforeAdvertising(t *testing.T) {
	const serverRemote = "github.com/example/server-repository"
	remote, local, client, host, pool, slot := poolRegistrationFixture(t, t.Context(), serverRemote, os.Getenv("AMUX_INTEGRATION") == "1", nil)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	defer remote.Close()
	defer local.Close()
	defer host.Close()
	defer host.Config.Handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())

	config := PoolConfig{Store: local, Client: client, PoolID: pool.ID}
	if os.Getenv("AMUX_INTEGRATION") != "1" {
		config.resolvePresenceCheckout = fixturePresenceCheckout(poolFixtureUpstream)
	}
	if err := poolPresence(ctx, config, *pool, slot, false); err == nil {
		t.Fatal("wrong local repository was accepted")
	}
	presence, err := taskAgentPresence(ctx, remote, pool.Project)
	if err != nil || len(presence) != 0 {
		t.Fatalf("wrong binding advertised activity: presence=%+v err=%v", presence, err)
	}
	targets, err := remote.Targets(ctx, pool.Project, time.Now().UTC())
	if err != nil || len(targets) != 0 {
		t.Fatalf("wrong binding registered a target: targets=%+v err=%v", targets, err)
	}
	updated, err := local.WorkerPoolSlots(ctx, pool.ID)
	if err != nil || len(updated) != 1 || updated[0].Owner != slot.Owner || updated[0].RunID != slot.RunID {
		t.Fatalf("binding failure changed durable slot ownership: slots=%+v err=%v", updated, err)
	}
}

func TestPoolPresenceRetriesLostRegistrationAckWithCurrentOwnerAndStableLifetime(t *testing.T) {
	setupStarted := time.Now()
	ctx := t.Context()
	trace := make(chan registrationTrace, 8)
	transport := &loseRegistrationAck{base: http.DefaultTransport, trace: trace}
	remote, local, client, host, pool, slot := poolRegistrationFixture(t, ctx, "", false, transport)
	defer remote.Close()
	defer local.Close()
	defer host.Close()
	defer host.Config.Handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())

	task, err := remote.InsertTask(ctx, storage.TaskInsert{Project: pool.Project, Title: "owner generation", Reporter: "test"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	conversation, err := remote.CreateConversation(ctx, pool.Project, task.ID, &slot.Owner)
	if err != nil {
		t.Fatal(err)
	}
	run := storage.WorkerRun{ID: uuid.NewString(), Server: host.URL, Project: pool.Project, ConversationID: conversation.ID, Directory: pool.Directory, Owner: slot.Owner}
	if err := local.AttachWorkerPoolRun(ctx, pool.ID, slot.ID, run); err != nil {
		t.Fatal(err)
	}
	prepared, err := local.PrepareWorkerInstance(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := local.ActivateWorkerInstance(ctx, run.ID, prepared.PendingInstanceID); err != nil {
		t.Fatal(err)
	}
	current, err := poolSlot(ctx, local, pool.ID, slot.ID)
	if err != nil {
		t.Fatal(err)
	}
	currentRun, err := local.WorkerRun(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	currentOwner := currentRun.Owner
	clientRun := uuid.NewString()
	setupElapsed := time.Since(setupStarted)
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	executionStarted := time.Now()
	if err := poolPresence(ctx, PoolConfig{Store: local, Client: client, PoolID: pool.ID, ClientRun: clientRun}, *pool, current, true); err != nil {
		t.Fatalf("registration after setup %s and execution %s: %v", setupElapsed, time.Since(executionStarted), err)
	}
	if transport.calls.Load() != 2 {
		t.Fatalf("registration attempts=%d, want lost acknowledgement and idempotent retry", transport.calls.Load())
	}
	var requests []registrationTrace
	for len(requests) < 3 {
		select {
		case request := <-trace:
			requests = append(requests, request)
		case <-ctx.Done():
			t.Fatalf("captured %d requests before timeout", len(requests))
		}
	}
	first, retry, report := requests[0], requests[1], requests[2]
	if first.path != retry.path || !strings.HasSuffix(first.path, "/task-targets") || first.origin != retry.origin || !reflect.DeepEqual(first.registration, retry.registration) {
		t.Fatalf("registration retry changed its identity: first=%+v retry=%+v", first, retry)
	}
	if first.origin != currentOwner || first.registration.Generation != currentOwner.InstanceID {
		t.Fatalf("registration used stale owner generation: origin=%+v generation=%q want=%+v", first.origin, first.registration.Generation, currentOwner)
	}
	if !strings.HasSuffix(report.path, "/worker-presence") || report.report.Sequence != current.ReportSequence+1 || report.report.ClientRun == nil || *report.report.ClientRun != clientRun {
		t.Fatalf("presence lost persisted sequence/client lifetime: %+v", report)
	}
	machineOS, hostname := poolMachineMetadata()
	if report.report.OS != machineOS || hostname == nil || report.report.Hostname == nil || *report.report.Hostname != *hostname {
		t.Fatalf("presence omitted host envelope: %+v", report.report)
	}
	updated, err := local.WorkerPoolSlots(ctx, pool.ID)
	if err != nil || len(updated) != 1 || updated[0].Owner != currentOwner || updated[0].RunID != run.ID {
		t.Fatalf("registration retry changed durable run ownership: %+v err=%v", updated, err)
	}
	registered, err := remote.Targets(ctx, pool.Project, time.Now().UTC())
	if err != nil || len(registered) != 1 || registered[0].Target.Origin != currentOwner || registered[0].Target.Generation != currentOwner.InstanceID {
		t.Fatalf("registered target=%+v err=%v", registered, err)
	}
	omitPoolSlot(PoolConfig{Store: local, Client: client, PoolID: pool.ID, ClientRun: clientRun}, *pool, current)
	shutdown := <-trace
	if !strings.HasSuffix(shutdown.path, "/worker-presence") || len(shutdown.report.Agents) != 0 || shutdown.report.OS != machineOS || hostname == nil || shutdown.report.Hostname == nil || *shutdown.report.Hostname != *hostname {
		t.Fatalf("shutdown did not send an empty inventory with machine metadata: %+v", shutdown)
	}
}

func TestPoolRegistrationFixtureClosesResourcesAtSubtestEnd(t *testing.T) {
	var remote, local *storage.Store
	var host *httptest.Server
	defer func() {
		if remote != nil {
			_ = remote.Close()
		}
		if local != nil {
			_ = local.Close()
		}
		if host != nil {
			host.Close()
		}
	}()
	if !t.Run("fixture", func(t *testing.T) {
		remote, local, _, host, _, _ = poolRegistrationFixture(t, t.Context(), "", false, http.DefaultTransport)
	}) {
		t.Fatal("fixture failed")
	}
	if _, err := remote.Project(t.Context(), "pool-registration"); err == nil {
		t.Error("remote store remains open")
	}
	if _, err := local.WorkerPools(t.Context(), ""); err == nil {
		t.Error("local store remains open")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, host.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	if response, err := host.Client().Do(req); err == nil {
		response.Body.Close()
		t.Error("fixture server remains reachable")
	}
}

func poolRegistrationFixture(t *testing.T, ctx context.Context, boundRemote string, localRepo bool, transport http.RoundTripper) (*storage.Store, *storage.Store, *gatewayclient.Client, *httptest.Server, *storage.WorkerPool, storage.WorkerPoolSlot) {
	t.Helper()
	remote, err := openWorkerFixture(ctx, filepath.Join(t.TempDir(), "remote.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = remote.Close() })
	project := storage.Project{Ident: "pool-registration", ChannelName: "pool-registration", Kind: "adhoc"}
	if boundRemote != "" {
		project.Kind = "repo"
		project.CanonicalRemote = &boundRemote
	}
	if err := remote.InsertProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	handler, err := server.NewHandler(remote, "pool-registration-secret")
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(handler)
	t.Cleanup(host.Close)
	t.Cleanup(func() {
		_ = handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	})
	client, err := gatewayclient.New(host.URL, "pool-registration-secret", &http.Client{Transport: transport})
	if err != nil {
		t.Fatal(err)
	}
	local, err := openWorkerFixture(ctx, filepath.Join(t.TempDir(), "local.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = local.Close() })
	directory := t.TempDir()
	if localRepo {
		runGit(t, directory, "init", "-q")
		runGit(t, directory, "remote", "add", "origin", "git@github.com:example/native-pool.git")
	}
	osName := runtime.GOOS
	if osName == "darwin" {
		osName = "macos"
	}
	pool, err := local.CreateWorkerPool(ctx, storage.WorkerPool{
		ID: uuid.NewString(), Server: host.URL, Project: project.Ident, Directory: directory,
		Provider: "codex", OS: osName,
	})
	if err != nil {
		t.Fatal(err)
	}
	slots, err := local.WorkerPoolSlots(ctx, pool.ID)
	if err != nil || len(slots) != 1 {
		t.Fatalf("pool slots=%+v err=%v", slots, err)
	}
	return remote, local, client, host, pool, slots[0]
}

func runGit(t *testing.T, directory string, args ...string) {
	t.Helper()
	command := exec.Command("git", append([]string{"-C", directory}, args...)...)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, output)
	}
}

func TestProjectInboxSharedTickKeepsNudgesOutOfTaskWorker(t *testing.T) {
	remote, local, client, host, pool, slot := poolRegistrationFixture(t, t.Context(), "", false, http.DefaultTransport)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	defer remote.Close()
	defer local.Close()
	defer host.Close()
	defer host.Config.Handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	runtime, err := server.NewGatewayFISM(remote, 7, 7)
	if err != nil {
		t.Fatal(err)
	}
	routerCtx, stopRouter := context.WithCancel(ctx)
	routerDone := make(chan error, 1)
	ready := make(chan struct{})
	go func() { routerDone <- runtime.Run(routerCtx, ready) }()
	defer func() {
		stopRouter()
		select {
		case err := <-routerDone:
			if err != nil {
				t.Errorf("inbox router shutdown: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("inbox router did not stop")
		}
	}()
	opened := make(chan storage.WorkerRun, 1)
	sessions := make(chan *poolFixtureSession, 1)
	release := make(chan struct{})
	open := func(openCtx context.Context, run storage.WorkerRun, sink conversation.Sink) (providers.Session, error) {
		if err := sink(openCtx, conversation.Event{Kind: "session_ready", SessionID: "pool-native"}); err != nil {
			return nil, err
		}
		session := &poolFixtureSession{done: make(chan struct{}), sink: sink, started: make(chan string, 4), release: release}
		opened <- run
		sessions <- session
		return session, nil
	}
	poolCtx, stopPool := context.WithCancel(ctx)
	poolDone := make(chan error, 1)
	go func() {
		poolDone <- RunPool(poolCtx, PoolConfig{Store: local, Client: client, resolvePresenceCheckout: resolveAdhocPoolCheckout, PoolID: pool.ID, Open: open, PollInterval: 10 * time.Millisecond, HeartbeatInterval: 20 * time.Millisecond})
	}()
	defer func() {
		stopPool()
		select {
		case err := <-poolDone:
			if err != nil {
				t.Errorf("inbox pool shutdown: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("inbox pool did not stop")
		}
	}()
	for {
		agents, err := taskAgentPresence(ctx, remote, pool.Project)
		if err != nil {
			t.Fatal(err)
		}
		if len(agents) == 1 && agents[0].Origin == slot.Owner && agents[0].AutoAssign {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("pool did not advertise")
		case <-time.After(10 * time.Millisecond):
		}
	}
	if err := remote.ReconcilePresence(ctx, time.Now().Add(31*time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := remote.InsertTask(ctx, storage.TaskInsert{Project: pool.Project, Title: "Inbox worker context", Reporter: "fixture"}, nil); err != nil {
		t.Fatal(err)
	}
	tick := func() fism.Event {
		t.Helper()
		result, err := remote.AcceptObservation(ctx, runtime.Registry(), fism.EmitRequest{ID: "clock.tick", Version: 1, Source: "clock", Payload: []byte(`{}`)})
		if err != nil {
			t.Fatal(err)
		}
		return result.Event
	}
	tick()
	var run storage.WorkerRun
	select {
	case run = <-opened:
	case <-ctx.Done():
		t.Fatal("worker did not adopt task")
	}
	var session *poolFixtureSession
	select {
	case session = <-sessions:
	case <-ctx.Done():
		t.Fatal("worker session did not open")
	}
	select {
	case <-session.started:
	case <-ctx.Done():
		t.Fatal("initial prompt did not start")
	}
	for {
		agents, err := taskAgentPresence(ctx, remote, pool.Project)
		if err != nil {
			t.Fatal(err)
		}
		current := false
		for _, agent := range agents {
			if agent.Origin == run.Owner && agent.State != "gone" {
				current = true
			}
		}
		if current {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("resumed worker did not advertise its exact native identity")
		case <-time.After(10 * time.Millisecond):
		}
	}
	if err := remote.InsertProject(ctx, storage.Project{Ident: "inbox-sender", ChannelName: "none", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	delegated, err := remote.DelegateTask(ctx, storage.TaskDelegationInput{SourceProject: "inbox-sender", TargetProject: pool.Project, Title: "FIFO nudge fixture", Reporter: "user"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	pendingTick := tick()
	for {
		pending, err := remote.PendingObservations(ctx, 200)
		if err != nil {
			t.Fatal(err)
		}
		complete := true
		for _, observation := range pending {
			if observation.Event.UID == pendingTick.UID {
				complete = false
				break
			}
		}

		if complete {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("project inbox tick did not complete")
		case <-time.After(10 * time.Millisecond):
		}
	}
	commands, err := remote.ConversationCommands(ctx, pool.Project, run.ConversationID, 0, 100)
	if err != nil || len(commands) != 1 || session.promptCount.Load() != 1 {
		t.Fatalf("task worker should receive only the assigned prompt: commands=%+v count=%d err=%v", commands, session.promptCount.Load(), err)
	}
	unread, err := remote.GetUnconfirmedProjectMessages(ctx, pool.Project, run.Owner.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	for _, message := range unread {
		if message.ID == delegated.MessageID {
			close(release)
			return
		}
	}
	t.Fatal("delegated task message did not remain in the project inbox")
}

// captureRequestBody lets test transports inspect a request while forwarding
// the same bytes, without depending on the optional replay callback.
func captureRequestBody(request *http.Request) (*http.Request, []byte, error) {
	if request.Body == nil {
		return nil, nil, errors.New("fixture request has no body")
	}
	data, readErr := io.ReadAll(request.Body)
	closeErr := request.Body.Close()
	if err := errors.Join(readErr, closeErr); err != nil {
		return nil, nil, err
	}
	copy := request.Clone(request.Context())
	copy.Body = io.NopCloser(bytes.NewReader(data))
	return copy, data, nil
}

func TestReviewPoolFixtureNotificationsRespectCancellation(t *testing.T) {
	tests := []struct {
		name  string
		setup func() (func(context.Context) error, func())
	}{
		{name: "prompt", setup: func() (func(context.Context) error, func()) {
			prompt := make(chan struct{}, 1)
			prompt <- struct{}{}
			session := &reviewPoolPromptSession{prompt: prompt, reviewPoolSession: &reviewPoolSession{
				sink: func(ctx context.Context, _ conversation.Event) error { return ctx.Err() },
			}}
			return func(ctx context.Context) error { _, err := session.Prompt(ctx, "test"); return err }, func() { <-prompt }
		}},
		{name: "open", setup: func() (func(context.Context) error, func()) {
			opened := make(chan reviewPoolOpenedRun, 1)
			opened <- reviewPoolOpenedRun{}
			return func(ctx context.Context) error { return notifyReviewPoolOpened(ctx, opened, reviewPoolOpenedRun{}) }, func() { <-opened }
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			notify, drain := tt.setup()
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- notify(ctx) }()
			cancel()
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) {
					t.Errorf("notification error\n Recv: %v\n Want: %v", err, context.Canceled)
				}
			case <-time.After(time.Second):
				// Drain the full queue before joining a blocked fixture.
				drain()
				<-done
				t.Fatal("notification blocked on a full channel after cancellation")
			}
		})
	}
}

type reviewPoolSession struct {
	done      chan struct{}
	sink      conversation.Sink
	nativeID  string
	closeOnce sync.Once
}

type reviewPoolOpenedRun struct {
	run    storage.WorkerRun
	prompt chan struct{}
}

func (s *reviewPoolSession) Prompt(ctx context.Context, _ string) (string, error) {
	if err := s.sink(ctx, conversation.Event{Kind: "turn_completed", SessionID: s.nativeID, Status: "end_turn"}); err != nil {
		return "", err
	}
	return "end_turn", nil
}

func (s *reviewPoolSession) ResolvePermission(context.Context, string, string) error { return nil }
func (s *reviewPoolSession) Done() <-chan struct{}                                   { return s.done }
func (s *reviewPoolSession) Err() error                                              { return nil }
func (s *reviewPoolSession) Close() error {
	s.closeOnce.Do(func() { close(s.done) })
	return nil
}

func TestRunPoolClaimsFallbackReviewWithFreshContext(t *testing.T) {
	setupStarted := time.Now()
	ctx := t.Context()

	remote, err := openWorkerFixture(ctx, filepath.Join(t.TempDir(), "remote.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer remote.Close()
	if err = remote.InsertProject(ctx, storage.Project{Ident: "review-pool", ChannelName: "review-pool", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	source, err := remote.InsertTask(ctx, storage.TaskInsert{Project: "review-pool", Title: "Implement feature", Reporter: "test"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	handler, err := server.NewHandler(remote, "review-pool-secret")
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(handler)
	defer host.Close()
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	client, err := gatewayclient.New(host.URL, "review-pool-secret", nil)
	if err != nil {
		t.Fatal(err)
	}
	local, err := openWorkerFixture(ctx, filepath.Join(t.TempDir(), "local.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer local.Close()
	osName := runtime.GOOS
	if osName == "darwin" {
		osName = "macos"
	}
	pool, err := local.CreateWorkerPool(ctx, storage.WorkerPool{ID: uuid.NewString(), Server: host.URL, Project: "review-pool", Directory: t.TempDir(), Provider: "codex", OS: osName})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("review pool fixture setup: %s", time.Since(setupStarted))

	opened := make(chan reviewPoolOpenedRun, 3)
	var openCount atomic.Int32
	open := func(openCtx context.Context, run storage.WorkerRun, sink conversation.Sink) (providers.Session, error) {
		if run.NativeSessionID != "" {
			return nil, fmt.Errorf("new task run reused native session %q", run.NativeSessionID)
		}
		n := openCount.Add(1)
		session := &reviewPoolSession{done: make(chan struct{}), sink: sink, nativeID: fmt.Sprintf("review-pool-native-%d", n)}
		if err := sink(openCtx, conversation.Event{Kind: "session_ready", SessionID: session.nativeID}); err != nil {
			return nil, err
		}
		entry := reviewPoolOpenedRun{run: run, prompt: make(chan struct{}, 1)}
		if err := notifyReviewPoolOpened(openCtx, opened, entry); err != nil {
			return nil, err
		}
		return &reviewPoolPromptSession{reviewPoolSession: session, prompt: entry.prompt}, nil
	}

	poolCtx, stopPool := context.WithCancel(t.Context())
	poolDone := make(chan struct{})
	var poolErr error
	go func() {
		poolErr = RunPool(poolCtx, PoolConfig{Store: local, Client: client, resolvePresenceCheckout: resolveAdhocPoolCheckout, PoolID: pool.ID, Open: open, PollInterval: 10 * time.Millisecond, HeartbeatInterval: 20 * time.Millisecond})
		close(poolDone)
	}()
	defer func() {
		stopPool()
		select {
		case <-poolDone:
			if poolErr != nil {
				t.Errorf("worker pool shutdown: %v", poolErr)
			}
		case <-time.After(3 * time.Second):
			t.Error("worker pool did not stop")
		}
	}()

	sourceStarted := time.Now()
	ctx, cancelSource := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancelSource()
	var reviewStarted time.Time
	defer func() {
		if !reviewStarted.IsZero() {
			t.Logf("fallback review phase: %s", time.Since(reviewStarted))
		} else {
			t.Logf("source phase: %s", time.Since(sourceStarted))
		}
	}()
	waitFor := func(label string, condition func() (bool, error)) {
		t.Helper()
		for {
			ok, err := condition()
			if err != nil {
				t.Fatalf("%s: %v", label, err)
			}
			if ok {
				return
			}
			select {
			case <-ctx.Done():
				t.Fatalf("timed out waiting for %s", label)
			case <-poolDone:
				t.Fatalf("worker pool exited waiting for %s: %v", label, poolErr)
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	waitFor("pool review capability presence", func() (bool, error) {
		presence, err := taskAgentPresence(ctx, remote, pool.Project)
		return hasOneLiveFreshReviewPresence(presence), err
	})
	if err = remote.ReconcileAssignments(ctx, time.Now().Add(31*time.Second)); err != nil {
		t.Fatal(err)
	}
	var sourceConversation string
	waitFor("source assignment", func() (bool, error) {
		conversations, err := remote.TaskConversations(ctx, pool.Project, source.ID, "", 10)
		if err == nil && len(conversations) == 1 {
			sourceConversation = conversations[0].ID
		}
		return sourceConversation != "", err
	})
	sourceRun := receiveReviewPoolRun(t, ctx, opened, poolDone, &poolErr, "source provider prompt")
	waitReviewPoolPrompt(t, ctx, sourceRun.prompt, poolDone, &poolErr, "source")
	sourceDetail, err := remote.Task(ctx, pool.Project, source.ID)
	if err != nil || sourceDetail.Task.OwnerOrigin == nil || sourceDetail.Task.OwnerOrigin.Provider != "codex" {
		t.Fatalf("source ownership = %+v, err = %v", sourceDetail, err)
	}
	implementer := sourceDetail.Task.OwnerOrigin
	if _, err = remote.CompleteTaskWork(ctx, pool.Project, source.ID, strings.Repeat("a", 40), implementer); err != nil {
		t.Fatal(err)
	}
	reviews, err := remote.TaskReviewChildren(ctx, pool.Project, source.ID)
	if err != nil || len(reviews) != 2 {
		t.Fatalf("source review children = %+v, err = %v", reviews, err)
	}
	for _, review := range reviews {
		if review.Status != "todo" || !containsReviewLabel(review.Labels, "review-exclude:"+sourceDetail.Task.OwnerOrigin.SessionID) || !containsReviewLabel(review.Labels, "review-provider:claude") {
			t.Fatalf("review did not preserve contributor/provider preferences: %+v", review)
		}
	}
	t.Logf("source phase: %s", time.Since(sourceStarted))
	cancelSource()
	reviewStarted = time.Now()
	var cancelReview context.CancelFunc
	ctx, cancelReview = context.WithTimeout(t.Context(), 20*time.Second)
	defer cancelReview()
	waitFor("source run release", func() (bool, error) {
		slots, err := local.WorkerPoolSlots(ctx, pool.ID)
		return err == nil && len(slots) == 1 && slots[0].RunID == "", err
	})
	waitFor("fresh review capability re-advertised", func() (bool, error) {
		presence, err := taskAgentPresence(ctx, remote, pool.Project)
		return hasOneLiveFreshReviewPresence(presence), err
	})

	// The only slot is Codex and misses the preferred Claude provider. It now
	// offers a new task agent, never the contributor's session, and its
	// fresh-context capability allows that agent to take fallback.
	if err = remote.ReconcileAssignments(ctx, time.Now().Add(31*time.Second)); err != nil {
		t.Fatal(err)
	}
	waitFor("one fallback review claimed", func() (bool, error) {
		for i := range reviews {
			current, err := remote.Task(ctx, pool.Project, reviews[i].ID)
			if err != nil {
				return false, err
			}
			reviews[i] = current.Task
		}
		claimed := 0
		for _, review := range reviews {
			if review.Status == "in_progress" && review.OwnerOrigin != nil && review.OwnerOrigin.SessionID != sourceDetail.Task.OwnerOrigin.SessionID {
				claimed++
			}
		}
		return claimed == 1, nil
	})
	claimed := 0
	var reviewTask storage.Task
	for _, review := range reviews {
		if review.Status == "in_progress" {
			claimed++
			reviewTask = review
		}
	}
	if claimed != 1 {
		t.Fatalf("reviews after one scheduler tick = %+v; want exactly one claimed", reviews)
	}
	reviewRun := receiveReviewPoolRun(t, ctx, opened, poolDone, &poolErr, "fallback review provider prompt")
	waitReviewPoolPrompt(t, ctx, reviewRun.prompt, poolDone, &poolErr, "fallback review")
	if sourceRun.run.ID == reviewRun.run.ID || sourceRun.run.ConversationID == reviewRun.run.ConversationID {
		t.Fatalf("review reused source run/conversation: source=%+v review=%+v", sourceRun.run, reviewRun.run)
	}
	currentReview, err := remote.Task(ctx, pool.Project, reviewTask.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = remote.UpdateTaskWorkflow(ctx, pool.Project, reviewTask.ID, storage.TaskWorkflowUpdate{Status: "done", Changeset: json.RawMessage("null")}, currentReview.Task.OwnerOrigin); err != nil {
		t.Fatal(err)
	}
	parent, err := remote.Task(ctx, pool.Project, source.ID)
	if err != nil || parent.Task.Status != "done" {
		t.Fatalf("fallback review reopened the completed software task: %+v %v", parent, err)
	}
	children, err := remote.TaskReviewChildren(ctx, pool.Project, reviewTask.ID)
	if err != nil || len(children) != 0 {
		t.Fatalf("completed review task has recursive review children %+v, err = %v", children, err)
	}
}

type reviewPoolPromptSession struct {
	*reviewPoolSession
	prompt chan struct{}
}

func (s *reviewPoolPromptSession) Prompt(ctx context.Context, text string) (string, error) {
	select {
	case s.prompt <- struct{}{}:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	return s.reviewPoolSession.Prompt(ctx, text)
}

func notifyReviewPoolOpened(ctx context.Context, opened chan<- reviewPoolOpenedRun, run reviewPoolOpenedRun) error {
	select {
	case opened <- run:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func receiveReviewPoolRun(t *testing.T, ctx context.Context, opened <-chan reviewPoolOpenedRun, poolDone <-chan struct{}, poolErr *error, label string) reviewPoolOpenedRun {
	t.Helper()
	select {
	case run := <-opened:
		return run
	case <-ctx.Done():
		t.Fatalf("timed out waiting for %s", label)
	case <-poolDone:
		t.Fatalf("worker pool exited waiting for %s: %v", label, *poolErr)
	}
	return reviewPoolOpenedRun{}
}

func waitReviewPoolPrompt(t *testing.T, ctx context.Context, prompt <-chan struct{}, poolDone <-chan struct{}, poolErr *error, label string) {
	t.Helper()
	select {
	case <-prompt:
	case <-ctx.Done():
		t.Fatalf("%s provider prompt did not start: %v", label, ctx.Err())
	case <-poolDone:
		t.Fatalf("worker pool exited before %s provider prompt: %v", label, *poolErr)
	}
}

func containsReviewLabel(labels []string, want string) bool {
	for _, label := range labels {
		if label == want {
			return true
		}
	}
	return false
}

func hasOneLiveFreshReviewPresence(presence []storage.AgentPresence) bool {
	live := 0
	ready := false
	for _, agent := range presence {
		if agent.State == "gone" {
			continue
		}
		live++
		ready = !agent.Busy && agent.AutoAssign && agent.ReviewContextClear
	}
	return live == 1 && ready
}

// taskAgentPresence reads the project's presence without the pool's chat
// agent, which is advertised beside the slots and never takes a task.
func taskAgentPresence(ctx context.Context, remote *storage.Store, project string) ([]storage.AgentPresence, error) {
	all, err := remote.Presence(ctx, project)
	agents := make([]storage.AgentPresence, 0, len(all))
	for _, entry := range all {
		if !strings.HasSuffix(entry.Source, "/chat") {
			agents = append(agents, entry)
		}
	}
	return agents, err
}

// sessionSlot returns the slot that runs a session.
func sessionSlot(slots []storage.WorkerPoolSlot, session string) (storage.WorkerPoolSlot, bool) {
	for _, slot := range slots {
		if slot.Owner.SessionID == session {
			return slot, true
		}
	}
	return storage.WorkerPoolSlot{}, false
}

// slotOffersNewSession reports whether the pool's only slot is idle and
// advertises a session other than the one that just ran on it.
func slotOffersNewSession(ctx context.Context, local, remote *storage.Store, pool *storage.WorkerPool, previous string) (bool, error) {
	slots, err := local.WorkerPoolSlots(ctx, pool.ID)
	if err != nil || len(slots) != 1 || slots[0].RunID != "" || slots[0].Owner.SessionID == previous {
		return false, err
	}
	presence, err := taskAgentPresence(ctx, remote, pool.Project)
	for _, agent := range presence {
		if agent.Origin == slots[0].Owner && agent.State == "idle" && agent.AutoAssign && !agent.Busy {
			return true, nil
		}
	}
	return false, err
}

// poolEnrollmentTransport sends an API-key client's registrations the way an
// enrolled pool does: its slots as ordinal 1 and its saved chat session as the
// chat agent. HTTP test gateways cannot carry enrolled client certificates.
type poolEnrollmentTransport struct {
	chatSession func() string
}

func (t poolEnrollmentTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/task-targets") {
		forward, body, err := captureRequestBody(r)
		if err != nil {
			return nil, err
		}
		var registration map[string]json.RawMessage
		if err := json.Unmarshal(body, &registration); err != nil {
			return nil, err
		}
		delete(registration, "display_name")
		registration["slot"] = json.RawMessage("1")
		if r.Header.Get("X-Agent-Session-Id") == t.chatSession() {
			registration["slot"], registration["chat"] = json.RawMessage("0"), json.RawMessage("true")
		}
		if body, err = json.Marshal(registration); err != nil {
			return nil, err
		}
		forward.Body = io.NopCloser(bytes.NewReader(body))
		forward.ContentLength = int64(len(body))
		r = forward
	}
	return http.DefaultTransport.RoundTrip(r)
}

// enrolledPoolFixture serves a gateway that treats every request as one
// enrolled machine, and saves a pool on that machine.
func enrolledPoolFixture(t *testing.T, ctx context.Context) (*storage.Store, *storage.Store, *gatewayclient.Client, *storage.WorkerPool) {
	t.Helper()
	remote, err := openWorkerFixture(ctx, filepath.Join(t.TempDir(), "remote.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = remote.Close() })
	if err = remote.InsertProject(ctx, storage.Project{Ident: "fixture", ChannelName: "fixture", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	gateway, err := server.NewHandler(remote, "fixture-key")
	if err != nil {
		t.Fatal(err)
	}
	machine := uuid.NewString()
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gateway.ServeHTTP(w, r.WithContext(auth.WithEnrolledMachine(r.Context(), machine)))
	}))
	t.Cleanup(host.Close)
	t.Cleanup(func() {
		_ = gateway.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	})
	local, err := openWorkerFixture(ctx, filepath.Join(t.TempDir(), "local.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = local.Close() })
	var poolID atomic.Value
	client, err := gatewayclient.New(host.URL, "fixture-key", &http.Client{Transport: poolEnrollmentTransport{chatSession: func() string {
		id, _ := poolID.Load().(string)
		chat, _ := local.WorkerPoolChat(context.Background(), id)
		return chat.Owner.SessionID
	}}})
	if err != nil {
		t.Fatal(err)
	}
	osName := runtime.GOOS
	if osName == "darwin" {
		osName = "macos"
	}
	pool, err := local.CreateWorkerPool(ctx, storage.WorkerPool{ID: uuid.NewString(), Server: host.URL, Project: "fixture", Directory: t.TempDir(), Provider: "codex", OS: osName})
	if err != nil {
		t.Fatal(err)
	}
	poolID.Store(pool.ID)
	return remote, local, client, pool
}

// poolSlotCounts reports how many of a pool's slots run a task and how many
// are idle.
func poolSlotCounts(ctx context.Context, local *storage.Store, poolID string) (int, int, error) {
	slots, err := local.WorkerPoolSlots(ctx, poolID)
	busy := 0
	for _, slot := range slots {
		if slot.RunID != "" {
			busy++
		}
	}
	return busy, len(slots) - busy, err
}

type poolOpening struct {
	run     storage.WorkerRun
	session *poolFixtureSession
	release chan struct{}
}

func TestRunPoolRunsTaskAgentsConcurrentlyAndKeepsOneIdleSlot(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), poolFixtureWait)
	defer cancel()
	remote, local, client, pool := enrolledPoolFixture(t, ctx)
	var tasks []*storage.Task
	for _, title := range []string{"first", "second"} {
		task, err := remote.InsertTask(ctx, storage.TaskInsert{Project: pool.Project, Title: title, Reporter: "user"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		tasks = append(tasks, task)
	}
	opened := make(chan poolOpening, 8)
	open := func(ctx context.Context, run storage.WorkerRun, sink conversation.Sink) (providers.Session, error) {
		if err := sink(ctx, conversation.Event{Kind: "session_ready", SessionID: "pool-native"}); err != nil {
			return nil, err
		}
		opening := poolOpening{run: run, release: make(chan struct{})}
		opening.session = &poolFixtureSession{done: make(chan struct{}), sink: sink, started: make(chan string, 1), release: opening.release}
		opened <- opening
		return opening.session, nil
	}
	poolCtx, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan error, 1)
	go func() {
		done <- RunPool(poolCtx, PoolConfig{Store: local, Client: client, resolvePresenceCheckout: resolveAdhocPoolCheckout, PoolID: pool.ID, Open: open, PollInterval: 10 * time.Millisecond, HeartbeatInterval: 20 * time.Millisecond})
	}()
	wait := func(label string, check func() (bool, error)) {
		t.Helper()
		for {
			ok, err := check()
			if err != nil {
				t.Fatalf("%s: %v", label, err)
			}
			if ok {
				return
			}
			select {
			case err := <-done:
				t.Fatalf("pool stopped during %s: %v", label, err)
			case <-ctx.Done():
				t.Fatalf("timed out waiting for %s", label)
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	slotCounts := func(busy, idle int) func() (bool, error) {
		return func() (bool, error) {
			gotBusy, gotIdle, err := poolSlotCounts(ctx, local, pool.ID)
			return gotBusy == busy && gotIdle == idle, err
		}
	}
	turnCompleted := func(conversationID string, turns int) func() (bool, error) {
		return func() (bool, error) {
			events, err := remote.ConversationEvents(ctx, pool.Project, conversationID, 0, 200)
			for _, event := range events {
				if event.Event.Kind == "turn_completed" {
					turns--
				}
			}
			return turns <= 0, err
		}
	}
	var runs []poolOpening
	// An agent is offered work once it has been idle for 30 seconds.
	for len(runs) < len(tasks) {
		if err := remote.ReconcileAssignments(ctx, time.Now().Add(31*time.Second)); err != nil {
			t.Fatal(err)
		}
		select {
		case opening := <-opened:
			runs = append(runs, opening)
		case err := <-done:
			t.Fatalf("pool stopped before both tasks started: %v", err)
		case <-ctx.Done():
			t.Fatalf("only %d of %d tasks started", len(runs), len(tasks))
		case <-time.After(50 * time.Millisecond):
		}
	}
	// Neither turn is released, so both prompts run at the same time.
	for _, opening := range runs {
		select {
		case <-opening.session.started:
		case <-ctx.Done():
			t.Fatal("both prompts did not run at the same time")
		}
	}
	wait("two busy slots beside the idle one", slotCounts(2, 1))
	owners := map[string]*agent.Origin{}
	for _, opening := range runs {
		conv, err := remote.Conversation(ctx, pool.Project, opening.run.ConversationID)
		if err != nil {
			t.Fatal(err)
		}
		detail, err := remote.Task(ctx, pool.Project, conv.TaskID)
		if err != nil || detail.Task.OwnerOrigin == nil {
			t.Fatalf("task owner %+v: %v", detail, err)
		}
		owners[opening.run.ID] = detail.Task.OwnerOrigin
	}
	// The first task asks a question and parks. Its slot is removed.
	parked, running := runs[0], runs[1]
	question, err := remote.AskTaskQuestion(ctx, pool.Project, parked.run.ConversationID, "Which branch?", nil, owners[parked.run.ID])
	if err != nil {
		t.Fatal(err)
	}
	close(parked.release)
	wait("parked task leaves its slot", slotCounts(1, 1))
	// Its answer is picked up by the idle slot while the second task runs.
	if _, err := remote.AnswerTaskQuestion(ctx, pool.Project, parked.run.ConversationID, question.ID, "Use main."); err != nil {
		t.Fatal(err)
	}
	var resumed poolOpening
	select {
	case resumed = <-opened:
	case err := <-done:
		t.Fatalf("pool stopped before the parked run resumed: %v", err)
	case <-ctx.Done():
		t.Fatal("parked run did not resume while another task was running")
	}
	select {
	case <-resumed.session.started:
	case <-ctx.Done():
		t.Fatal("resumed run did not receive the answer")
	}
	wait("resumed run beside the running task and an idle slot", slotCounts(2, 1))
	siblingStopped := running.session.closeOnce.Load()
	close(resumed.release)
	close(running.release)
	wait("resumed turn", turnCompleted(resumed.run.ConversationID, 2))
	wait("second turn", turnCompleted(running.run.ConversationID, 1))
	for _, opening := range []poolOpening{resumed, running} {
		conv, err := remote.Conversation(ctx, pool.Project, opening.run.ConversationID)
		if err != nil {
			t.Fatal(err)
		}
		detail, err := remote.Task(ctx, pool.Project, conv.TaskID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := remote.UpdateTaskWorkflow(ctx, pool.Project, conv.TaskID, storage.TaskWorkflowUpdate{Status: "done", Changeset: json.RawMessage("null")}, detail.Task.OwnerOrigin); err != nil {
			t.Fatal(err)
		}
	}
	wait("one idle slot after both tasks finished", slotCounts(0, 1))
	var remaining []storage.WorkerPoolSlot
	wait("idle slot presence", func() (bool, error) {
		var err error
		if remaining, err = local.WorkerPoolSlots(ctx, pool.ID); err != nil || len(remaining) != 1 || remaining[0].RunID != "" {
			return false, err
		}
		presence, err := taskAgentPresence(ctx, remote, pool.Project)
		for _, entry := range presence {
			if entry.Origin == remaining[0].Owner && entry.State == "idle" && entry.AutoAssign && !entry.Busy {
				return true, err
			}
		}
		return false, err
	})
	stop()
	var poolErr error
	select {
	case poolErr = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("pool did not stop")
	}
	tests := []struct {
		name string
		got  any
		want any
	}{
		{name: "tasks run on different sessions", got: runs[0].run.Owner.SessionID == runs[1].run.Owner.SessionID, want: false},
		{name: "parked run resumes as the same run", got: resumed.run.ID, want: parked.run.ID},
		{name: "parked run resumes on its task agent's session", got: resumed.run.Owner.SessionID, want: parked.run.Owner.SessionID},
		{name: "running task is not interrupted by the resume", got: siblingStopped, want: false},
		{name: "no run opens more often than expected", got: len(opened), want: 0},
		{name: "remaining slot offers a new session", got: remaining[0].Owner.SessionID == runs[0].run.Owner.SessionID || remaining[0].Owner.SessionID == runs[1].run.Owner.SessionID, want: false},
		{name: "pool stops cleanly", got: poolErr, want: error(nil)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.got != tt.want {
				t.Errorf("%s\n Recv: %#v\n Want %#v", tt.name, tt.got, tt.want)
			}
		})
	}
}

func TestRunPoolRequeuesTaskWhenProviderRefusesConcurrency(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), poolFixtureWait)
	defer cancel()
	remote, local, client, pool := enrolledPoolFixture(t, ctx)
	var tasks []*storage.Task
	for _, title := range []string{"first", "second"} {
		task, err := remote.InsertTask(ctx, storage.TaskInsert{Project: pool.Project, Title: title, Reporter: "user"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		tasks = append(tasks, task)
	}
	opened := make(chan poolOpening, 8)
	refused := make(chan storage.WorkerRun, 8)
	var opens atomic.Int32
	open := func(ctx context.Context, run storage.WorkerRun, sink conversation.Sink) (providers.Session, error) {
		if opens.Add(1) == 2 {
			refused <- run
			return nil, errors.New("provider refused the session: Too many concurrent sessions for this account")
		}
		if err := sink(ctx, conversation.Event{Kind: "session_ready", SessionID: "pool-native"}); err != nil {
			return nil, err
		}
		opening := poolOpening{run: run, release: make(chan struct{})}
		opening.session = &poolFixtureSession{done: make(chan struct{}), sink: sink, started: make(chan string, 1), release: opening.release}
		opened <- opening
		return opening.session, nil
	}
	// The hook holds the refused task until the test stops assigning work, so
	// the released task stays in the queue.
	reduced := make(chan int, 8)
	requeue := make(chan struct{})
	poolCtx, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan error, 1)
	go func() {
		done <- RunPool(poolCtx, PoolConfig{Store: local, Client: client, resolvePresenceCheckout: resolveAdhocPoolCheckout, PoolID: pool.ID, Open: open, PollInterval: 10 * time.Millisecond, HeartbeatInterval: 20 * time.Millisecond,
			ReduceTaskAgentLimit: func(ctx context.Context, running int) error {
				reduced <- running
				select {
				case <-requeue:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			}})
	}()
	var healthy poolOpening
	var limit int
	for started, lowered := false, false; !started || !lowered; {
		if err := remote.ReconcileAssignments(ctx, time.Now().Add(31*time.Second)); err != nil {
			t.Fatal(err)
		}
		select {
		case healthy = <-opened:
			started = true
			select {
			case <-healthy.session.started:
			case <-ctx.Done():
				t.Fatal("first task did not start")
			}
		case limit = <-reduced:
			lowered = true
		case err := <-done:
			t.Fatalf("pool stopped instead of lowering the limit: %v", err)
		case <-ctx.Done():
			t.Fatalf("the task agent limit was not lowered: started=%v", started)
		case <-time.After(50 * time.Millisecond):
		}
	}
	refusedRun := <-refused
	close(requeue)
	conv, err := remote.Conversation(ctx, pool.Project, refusedRun.ConversationID)
	if err != nil {
		t.Fatal(err)
	}
	var requeued storage.Task
	var busy, idle int
	for {
		detail, err := remote.Task(ctx, pool.Project, conv.TaskID)
		if err != nil {
			t.Fatalf("task was not requeued: status=%s owner=%+v busy=%d idle=%d opens=%d: %v", requeued.Status, requeued.OwnerOrigin, busy, idle, opens.Load(), err)
		}
		requeued = detail.Task
		if busy, idle, err = poolSlotCounts(ctx, local, pool.ID); err != nil {
			t.Fatal(err)
		}
		if requeued.Status == "todo" && busy == 1 && idle == 1 {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("pool stopped before the task returned to the queue: %v", err)
		case <-ctx.Done():
			t.Fatalf("task was not requeued: status=%s owner=%+v busy=%d idle=%d", requeued.Status, requeued.OwnerOrigin, busy, idle)
		case <-time.After(10 * time.Millisecond):
		}
	}
	slots, err := local.WorkerPoolSlots(ctx, pool.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, healthyHasSlot := sessionSlot(slots, healthy.run.Owner.SessionID)
	_, refusedHasSlot := sessionSlot(slots, refusedRun.Owner.SessionID)
	poolRunning := true
	select {
	case <-done:
		poolRunning = false
	default:
	}
	healthyInterrupted, loweredAgain := healthy.session.closeOnce.Load(), len(reduced)
	// The pool holds the chat lock file until it returns, and Windows cannot
	// remove the temp directory while that file is open.
	stop()
	if poolRunning {
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("pool did not stop")
		}
	}
	tests := []struct {
		name string
		got  any
		want any
	}{
		{name: "limit is lowered to the runs still active", got: limit, want: 1},
		{name: "limit is lowered once", got: loweredAgain, want: 0},
		{name: "refused task returns to the queue", got: requeued.Status, want: "todo"},
		{name: "refused task has no owner", got: requeued.OwnerOrigin == nil, want: true},
		{name: "running task keeps its slot", got: healthyHasSlot, want: true},
		{name: "running task is not interrupted", got: healthyInterrupted, want: false},
		{name: "refused session leaves the pool", got: refusedHasSlot, want: false},
		{name: "pool keeps running", got: poolRunning, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.got != tt.want {
				t.Errorf("%s\n Recv: %#v\n Want %#v", tt.name, tt.got, tt.want)
			}
		})
	}
}

func TestRunPoolStartsEveryTaskOnANewAgentAndKeepsItsChatAgent(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	remote, err := openWorkerFixture(ctx, filepath.Join(t.TempDir(), "remote.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer remote.Close()
	if err = remote.InsertProject(ctx, storage.Project{Ident: "fixture", ChannelName: "fixture", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	gateway, err := server.NewHandler(remote, "fixture-key")
	if err != nil {
		t.Fatal(err)
	}
	defer gateway.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	machine := auth.BearerPrincipal
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gateway.ServeHTTP(w, r.WithContext(auth.WithEnrolledMachine(r.Context(), machine)))
	}))
	defer host.Close()
	local, err := openWorkerFixture(ctx, filepath.Join(t.TempDir(), "local.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer local.Close()
	var poolID atomic.Value
	client, err := gatewayclient.New(host.URL, "fixture-key", &http.Client{Transport: poolEnrollmentTransport{chatSession: func() string {
		id, _ := poolID.Load().(string)
		chat, _ := local.WorkerPoolChat(context.Background(), id)
		return chat.Owner.SessionID
	}}})
	if err != nil {
		t.Fatal(err)
	}
	osName := runtime.GOOS
	if osName == "darwin" {
		osName = "macos"
	}
	pool, err := local.CreateWorkerPool(ctx, storage.WorkerPool{ID: uuid.NewString(), Server: host.URL, Project: "fixture", Directory: t.TempDir(), Provider: "codex", OS: osName})
	if err != nil {
		t.Fatal(err)
	}
	poolID.Store(pool.ID)
	var tasks []*storage.Task
	for _, title := range []string{"first", "second"} {
		task, err := remote.InsertTask(ctx, storage.TaskInsert{Project: pool.Project, Title: title, Reporter: "user"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		tasks = append(tasks, task)
	}
	opened := make(chan storage.WorkerRun, 2)
	open := func(ctx context.Context, run storage.WorkerRun, sink conversation.Sink) (providers.Session, error) {
		release := make(chan struct{})
		close(release)
		if err := sink(ctx, conversation.Event{Kind: "session_ready", SessionID: "pool-native"}); err != nil {
			return nil, err
		}
		opened <- run
		return &poolFixtureSession{done: make(chan struct{}), sink: sink, started: make(chan string, 1), release: release}, nil
	}
	var done chan error
	var stop context.CancelFunc
	start := func() {
		var poolCtx context.Context
		poolCtx, stop = context.WithCancel(ctx)
		done = make(chan error, 1)
		go func() {
			done <- RunPool(poolCtx, PoolConfig{Store: local, Client: client, resolvePresenceCheckout: resolveAdhocPoolCheckout, PoolID: pool.ID, Open: open, PollInterval: 10 * time.Millisecond, HeartbeatInterval: 20 * time.Millisecond})
		}()
	}
	halt := func() {
		t.Helper()
		stop()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("pool stopped with %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("pool did not stop")
		}
	}
	wait := func(label string, check func() (bool, error)) {
		t.Helper()
		for {
			ok, err := check()
			if err != nil {
				t.Fatalf("%s: %v", label, err)
			}
			if ok {
				return
			}
			select {
			case err := <-done:
				t.Fatalf("pool stopped during %s: %v", label, err)
			case <-ctx.Done():
				t.Fatalf("timed out waiting for %s", label)
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	// chatAgent reads the one chat registration and its live presence.
	chatAgent := func() (storage.RegisteredTarget, *storage.AgentPresence, error) {
		targets, err := remote.Targets(ctx, pool.Project, time.Now())
		if err != nil {
			return storage.RegisteredTarget{}, nil, err
		}
		var chats []storage.RegisteredTarget
		for _, target := range targets {
			if target.Agent != nil && target.Agent.Chat {
				chats = append(chats, target)
			}
		}
		if len(chats) != 1 {
			return storage.RegisteredTarget{}, nil, nil
		}
		presence, err := remote.Presence(ctx, pool.Project)
		for i := range presence {
			if presence[i].Source == pool.ID+"/chat" && presence[i].State != "gone" {
				return chats[0], &presence[i], err
			}
		}
		return chats[0], nil, err
	}
	var chat storage.RegisteredTarget
	var chatPresence *storage.AgentPresence
	waitChat := func(label string) {
		t.Helper()
		wait(label, func() (bool, error) {
			var err error
			chat, chatPresence, err = chatAgent()
			return chatPresence != nil, err
		})
	}

	start()
	owners := make([]agent.Origin, 0, len(tasks))
	agents := make([]string, 0, len(tasks))
	previous := ""
	for i, task := range tasks {
		wait("idle task agent", func() (bool, error) { return slotOffersNewSession(ctx, local, remote, pool, previous) })
		if err := remote.ReconcileAssignments(ctx, time.Now().Add(time.Duration(i)*31*time.Second)); err != nil {
			t.Fatal(err)
		}
		wait("provider for "+task.Title, func() (bool, error) { return len(opened) > 0, nil })
		run := <-opened
		detail, err := remote.Task(ctx, pool.Project, task.ID)
		if err != nil || detail.Task.OwnerOrigin == nil || detail.Task.OwnerOrigin.SessionID != run.Owner.SessionID {
			t.Fatalf("%s owner %+v run %+v earlier %+v: %v", task.Title, detail.Task.OwnerOrigin, run, owners, err)
		}
		identity, err := remote.AgentForExecution(ctx, pool.Project, *detail.Task.OwnerOrigin)
		if err != nil || identity == nil {
			t.Fatalf("%s agent identity %+v: %v", task.Title, identity, err)
		}
		owners, agents, previous = append(owners, *detail.Task.OwnerOrigin), append(agents, identity.AgentID), run.Owner.SessionID
		// A prompt still queued when the task finishes would be resumed as a follow-up.
		wait("turn for "+task.Title, func() (bool, error) {
			events, err := remote.ConversationEvents(ctx, pool.Project, run.ConversationID, 0, 100)
			for _, event := range events {
				if event.Event.Kind == "turn_completed" {
					return true, err
				}
			}
			return false, err
		})
		if _, err := remote.UpdateTaskWorkflow(ctx, pool.Project, task.ID, storage.TaskWorkflowUpdate{Status: "done", Changeset: json.RawMessage("null")}, detail.Task.OwnerOrigin); err != nil {
			t.Fatal(err)
		}
	}
	waitChat("chat agent presence")
	saved, err := local.WorkerPoolChat(ctx, pool.ID)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		got  any
		want any
	}{
		{name: "second task runs on a new session", got: owners[0].SessionID == owners[1].SessionID, want: false},
		{name: "second task runs as a new agent", got: agents[0] == agents[1], want: false},
		{name: "chat agent uses the saved session", got: chat.Target.Origin, want: saved.Owner},
		{name: "chat agent is not a task agent", got: chat.Agent.ID == agents[0] || chat.Agent.ID == agents[1], want: false},
		{name: "chat presence names the chat agent", got: chatPresence.AgentID != nil && *chatPresence.AgentID == chat.Agent.ID, want: true},
		{name: "chat presence reports the chat session", got: chatPresence.Origin, want: saved.Owner},
		{name: "chat agent is not assignable", got: chatPresence.AutoAssign || chatPresence.Busy, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.got != tt.want {
				t.Errorf("%s\n Recv: %#v\n Want %#v", tt.name, tt.got, tt.want)
			}
		})
	}

	halt()
	before := chat
	start()
	defer func() {
		if done != nil {
			halt()
		}
	}()
	wait("chat report after restart", func() (bool, error) {
		current, err := local.WorkerPoolChat(ctx, pool.ID)
		return current.ReportSequence > saved.ReportSequence+1, err
	})
	waitChat("chat agent presence after restart")
	restarted, err := local.WorkerPoolChat(ctx, pool.ID)
	if err != nil || restarted.Owner != saved.Owner || chat.Target.Origin != saved.Owner || chat.Agent.ID != before.Agent.ID || chat.Agent.DisplayName != before.Agent.DisplayName {
		t.Fatalf("restart changed the chat agent: saved=%+v restarted=%+v before=%+v after=%+v error=%v", saved, restarted, before.Agent, chat.Agent, err)
	}
	thread, err := remote.OpenFleetConversation(ctx, pool.Project, chat.Agent.ID, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	second := *pool
	second.ID, second.Directory = uuid.NewString(), t.TempDir()
	if _, err := local.CreateWorkerPool(ctx, second); err != nil {
		t.Fatal(err)
	}
	secondCtx, stopSecond := context.WithCancel(ctx)
	secondDone := make(chan error, 1)
	go func() {
		secondDone <- RunPool(secondCtx, PoolConfig{Store: local, Client: client, PoolID: second.ID,
			resolvePresenceCheckout: resolveAdhocPoolCheckout, PollInterval: 10 * time.Millisecond, HeartbeatInterval: 20 * time.Millisecond})
	}()
	defer func() {
		stopSecond()
		if err := <-secondDone; err != nil {
			t.Error(err)
		}
	}()
	wait("second pool online", func() (bool, error) { return slotOffersNewSession(ctx, local, remote, &second, "") })
	wait("shared chat heartbeats", func() (bool, error) {
		current, err := local.WorkerPoolChat(ctx, second.ID)
		return current.Owner == restarted.Owner && current.ReportSequence >= restarted.ReportSequence+5, err
	})
	waitChat("shared chat presence")
	continued, err := remote.OpenFleetConversation(ctx, pool.Project, thread.ID, time.Now())
	if err != nil || chat.Target.Origin != restarted.Owner || continued.Owner != thread.Owner || continued.Generation != thread.Generation {
		t.Fatalf("conversation after overlapping pools\n Recv: %+v, %+v, %v\n Want %+v, %+v", continued, chat.Target.Origin, err, thread, restarted.Owner)
	}
	halt()
	done = nil
	afterStop, err := local.WorkerPoolChat(ctx, second.ID)
	if err != nil {
		t.Fatal(err)
	}
	wait("second pool reporting shared session", func() (bool, error) {
		current, err := local.WorkerPoolChat(ctx, second.ID)
		return current.Owner == thread.Owner && current.ReportSequence >= afterStop.ReportSequence+2, err
	})
	waitChat("chat presence after reporter handoff")

}

func TestSlotRejected(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "conflict", err: fmt.Errorf("slot: %w", &gatewayclient.HTTPError{Status: 409}), want: true},
		{name: "bad request", err: &gatewayclient.HTTPError{Status: 400}, want: true},
		{name: "not found", err: &gatewayclient.HTTPError{Status: 404}, want: true},
		{name: "unauthorized", err: &gatewayclient.HTTPError{Status: 401}},
		{name: "server error", err: &gatewayclient.HTTPError{Status: 502}},
		{name: "unavailable", err: gatewayclient.ErrUnavailable},
		{name: "local error", err: errors.New("disk full")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := slotRejected(tt.err); got != tt.want {
				t.Errorf("slotRejected(%v)\n Recv: %#v\n Want %#v", tt.err, got, tt.want)
			}
		})
	}
}

func TestPoolSlotsDropKeepsOneIdleSlot(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	tests := []struct {
		name      string
		busy      map[string]bool
		idle      int
		drops     []string
		wantKept  []bool
		wantAdded int
		wantIdle  int
	}{
		{name: "busy slot leaves the idle one", busy: map[string]bool{"a": true}, idle: 1, drops: []string{"a"}, wantKept: []bool{true}, wantIdle: 1},
		{name: "idle slot is replaced", busy: map[string]bool{}, idle: 1, drops: []string{"a"}, wantKept: []bool{true}, wantAdded: 1, wantIdle: 1},
		{name: "third rejection in a minute stops the pool", busy: map[string]bool{}, idle: 1, drops: []string{"a", "b", "c"}, wantKept: []bool{true, true, false}, wantAdded: 2, wantIdle: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			added := 0
			slots := &poolSlots{idle: tt.idle, busy: tt.busy, drain: make(chan struct{}), add: func() error { added++; return nil }}
			var kept []bool
			for _, slot := range tt.drops {
				ok, err := slots.drop(slot, now)
				if err != nil {
					t.Fatal(err)
				}
				kept = append(kept, ok)
			}
			if fmt.Sprint(kept) != fmt.Sprint(tt.wantKept) || added != tt.wantAdded || slots.idle != tt.wantIdle {
				t.Errorf("drop(%v)\n Recv: kept=%v added=%d idle=%d\n Want kept=%v added=%d idle=%d", tt.drops, kept, added, slots.idle, tt.wantKept, tt.wantAdded, tt.wantIdle)
			}
		})
	}
}
