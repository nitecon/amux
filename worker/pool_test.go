package worker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/controllers"
	"github.com/nitecon/amux/conversation"
	"github.com/nitecon/amux/fism"
	server "github.com/nitecon/amux/gateway"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/providers"
	"github.com/nitecon/amux/storage"
)

type poolFixtureSession struct {
	done        chan struct{}
	closeOnce   atomic.Bool
	sink        conversation.Sink
	started     chan string
	release     <-chan struct{}
	promptCount atomic.Int32
}

// Models a dispatch authority retaining the task after acknowledging startup failure.
type retainedTaskFailureTransport struct {
	reports atomic.Int32
}

func (t *retainedTaskFailureTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.HasSuffix(r.URL.Path, "/provider-start-failed") {
		t.reports.Add(1)
		return &http.Response{StatusCode: http.StatusNoContent, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
	}
	return http.DefaultTransport.RoundTrip(r)
}

func TestQuarantinedPoolSlotKeepsRetainedTaskPausedAfterRestart(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	transport := &retainedTaskFailureTransport{}
	remote, local, client, _, pool, slot := poolRegistrationFixture(t, ctx, "", false, transport)
	config := PoolConfig{Store: local, Client: client, PoolID: pool.ID, PollInterval: time.Millisecond, HeartbeatInterval: time.Millisecond}
	if err := poolPresence(ctx, config, *pool, slot, false); err != nil {
		t.Fatal(err)
	}
	task, err := remote.InsertTask(ctx, storage.TaskInsert{Project: pool.Project, Title: "Retained task", Reporter: "test"}, &slot.Owner)
	if err != nil {
		t.Fatal(err)
	}
	assignment, err := remote.AdoptWorkerTask(ctx, pool.Project, task.ID, &slot.Owner, nil, "")
	if err != nil || assignment == nil {
		t.Fatalf("adopt task: %+v, %v", assignment, err)
	}
	run := storage.WorkerRun{ID: assignment.RunID, Server: pool.Server, Project: pool.Project, ConversationID: assignment.Conversation.ID, Directory: pool.Directory, Owner: slot.Owner}
	if err := local.AttachWorkerPoolRun(ctx, pool.ID, slot.ID, run); err != nil {
		t.Fatal(err)
	}
	if err := local.SetWorkerSlotStartFailure(ctx, slot.ID, "executable not found"); err != nil {
		t.Fatal(err)
	}
	var attempts atomic.Int32
	config.Open = func(context.Context, storage.WorkerRun, conversation.Sink) (providers.Session, error) {
		attempts.Add(1)
		return nil, errors.New("executable not found")
	}
	// Freeze the probe clock: each restarted slot may probe once, then must wait.
	now := time.Now()
	for restart := range 2 {
		slotCtx, stop := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- runPoolSlot(slotCtx, config, *pool, slot, func() time.Time { return now }) }()
		for {
			slots, err := local.WorkerPoolSlots(ctx, pool.ID)
			if err != nil {
				t.Fatal(err)
			}
			if attempts.Load() >= int32(restart+1) && slots[0].ReportSequence >= slot.ReportSequence+10 {
				slot = slots[0]
				break
			}
			select {
			case err := <-done:
				t.Fatalf("quarantined slot exited: %v", err)
			default:
			}
			if err := pause(ctx, time.Millisecond); err != nil {
				stop()
				<-done
				t.Fatal(err)
			}
		}
		stop()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if got := attempts.Load(); got != int32(restart+1) {
			t.Fatalf("provider starts = %d, want only %d health probes", got, restart+1)
		}
	}
	if transport.reports.Load() != 2 {
		t.Fatalf("failure reports = %d, want one per restart", transport.reports.Load())
	}
	detail, err := remote.Task(ctx, pool.Project, task.ID)
	if err != nil || detail.Task.OwnerOrigin == nil || *detail.Task.OwnerOrigin != run.Owner || detail.Task.Status != "in_progress" {
		t.Fatalf("retained task changed: %+v, %v", detail, err)
	}
}

func TestPoolProviderStartupFailureIsBounded(t *testing.T) {
	remote, local, client, host, pool, _ := poolRegistrationFixture(t, t.Context(), "", false, http.DefaultTransport)
	defer remote.Close()
	defer local.Close()
	defer host.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	task, err := remote.InsertTask(ctx, storage.TaskInsert{Project: pool.Project, Title: "Cannot start provider", Reporter: "test"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var attempts atomic.Int32
	done := make(chan error, 1)
	go func() {
		done <- RunPool(ctx, PoolConfig{Store: local, Client: client, PoolID: pool.ID, PollInterval: 10 * time.Millisecond,
			Open: func(context.Context, storage.WorkerRun, conversation.Sink) (providers.Session, error) {
				if attempts.Add(1) == 1 {
					return nil, errors.New("fixture startup temporarily unavailable")
				}
				return nil, errors.New("fixture executable not found")
			}})
	}()
	defer func() {
		cancel()
		<-done
	}()
	for {
		agents, err := remote.Presence(ctx, pool.Project)
		if err != nil {
			t.Fatal(err)
		}
		if len(agents) == 1 && agents[0].AutoAssign {
			break
		}
		if err := pause(ctx, 10*time.Millisecond); err != nil {
			t.Fatal(err)
		}
	}
	if err := remote.ReconcileAssignments(ctx, time.Now().Add(31*time.Second)); err != nil {
		t.Fatal(err)
	}
	for {
		detail, err := remote.Task(ctx, pool.Project, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		if detail.Task.Handoff != nil && detail.Task.OwnerOrigin == nil {
			break
		}
		if err := pause(ctx, 10*time.Millisecond); err != nil {
			t.Fatal(err)
		}
	}
	events, err := remote.ConversationEvents(ctx, pool.Project, task.ID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	failures := 0
	for _, event := range events {
		if event.Event.Status == "worker_failed" {
			failures++
			var data struct {
				Count int `json:"count"`
			}
			if json.Unmarshal(event.Event.Data, &data) != nil || data.Count != 3 {
				t.Fatalf("failure data = %s", event.Event.Data)
			}
		}
	}
	agents, err := remote.Presence(ctx, pool.Project)
	blocked := false
	for _, agent := range agents {
		if agent.State != "gone" {
			if agent.AutoAssign {
				t.Fatalf("failed slot advertised assignment capacity: %+v", agent)
			}
			blocked = true
		}
	}
	if err != nil || !blocked || attempts.Load() != 4 || failures != 1 {
		t.Fatalf("presence = %+v, %v; start attempts = %d; failure events = %d", agents, err, attempts.Load(), failures)
	}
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
	remote, err := storage.Open(ctx, filepath.Join(t.TempDir(), "remote.db"))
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
	local, err := storage.Open(ctx, filepath.Join(t.TempDir(), "local.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer local.Close()
	osName := runtime.GOOS
	if osName == "darwin" {
		osName = "macos"
	}
	pool, err := local.CreateWorkerPool(ctx, storage.WorkerPool{ID: uuid.NewString(), Server: host.URL, Project: "pool-test", Directory: t.TempDir(), Provider: "codex", OS: osName, SlotCount: 1})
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
	presence, err := remote.Presence(ctx, pool.Project)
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
	t.Run("polling", func(t *testing.T) { testRunPoolFollowUps(t, false) })
	t.Run("streamed", func(t *testing.T) { testRunPoolFollowUps(t, true) })
}

func testRunPoolFollowUps(t *testing.T, streamed bool) {
	t.Helper()

	setupCtx := t.Context()
	remote, err := storage.Open(setupCtx, filepath.Join(t.TempDir(), "remote.db"))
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
	local, err := storage.Open(setupCtx, filepath.Join(t.TempDir(), "local.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer local.Close()
	osName := runtime.GOOS
	if osName == "darwin" {
		osName = "macos"
	}
	pool, err := local.CreateWorkerPool(setupCtx, storage.WorkerPool{ID: uuid.NewString(), Server: host.URL, Project: "pool-flow", Directory: t.TempDir(), Provider: "codex", OS: osName, SlotCount: 1})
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
		poolDone <- RunPool(poolCtx, PoolConfig{Store: local, Client: client, PoolID: pool.ID, Open: open, StreamAssignments: streamed, PollInterval: 10 * time.Millisecond, HeartbeatInterval: 20 * time.Millisecond})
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
		presence, err := remote.Presence(ctx, pool.Project)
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
		presence, err := remote.Presence(ctx, pool.Project)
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
	waitFor("follow-up slot to return to idle", func() (bool, error) {
		presence, err := remote.Presence(ctx, pool.Project)
		for _, agent := range presence {
			if agent.Origin.SessionID == firstRun.Owner.SessionID && agent.AutoAssign && !agent.Busy {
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
