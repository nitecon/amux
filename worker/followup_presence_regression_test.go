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
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/auth"
	"github.com/nitecon/amux/conversation"
	server "github.com/nitecon/amux/gateway"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/identity/agent"
	"github.com/nitecon/amux/providers"
	"github.com/nitecon/amux/storage"
)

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

// task_block frees the slot like an open question: the slot takes other work,
// the task keeps its owner and blocker, and a user comment resumes the saved session.
func TestPoolResumesExternallyBlockedTask(t *testing.T) { testPoolFollowUpPresence(t, "block") }

func TestPoolTakesNewWorkWhileTaskIsBlocked(t *testing.T) {
	testPoolFollowUpPresence(t, "block_priority")
}

// A pool restarted after task_block, with the slot still attached to the run,
// returns the slot instead of waiting in checkout, then takes other work.
func TestPoolRestartReturnsSlotOfBlockedTask(t *testing.T) {
	testPoolFollowUpPresence(t, "block_restart")
}

// The owner clearing its own blocker resumes the detached saved session.
func TestPoolResumesTaskWhenOwnerClearsBlocker(t *testing.T) {
	testPoolFollowUpPresence(t, "block_owner_clear")
}

func testPoolFollowUpPresence(t *testing.T, interruption string) {
	blockMode := strings.HasPrefix(interruption, "block")
	priorityMode := interruption == "question_priority" || interruption == "block_priority" || interruption == "block_restart"
	questionMode := interruption == "question" || priorityMode || blockMode
	setup := t.Context()
	remote, err := storage.Open(setup, filepath.Join(t.TempDir(), "remote.db"))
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
	local, err := storage.Open(setup, filepath.Join(t.TempDir(), "local.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer local.Close()
	osName := runtime.GOOS
	if osName == "darwin" {
		osName = "macos"
	}
	pool, err := local.CreateWorkerPool(setup, storage.WorkerPool{ID: uuid.NewString(), Server: host.URL, Project: "fixture", Directory: t.TempDir(), Provider: "codex", OS: osName, SlotCount: 1})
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
			entries, err := remote.Presence(ctx, pool.Project)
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
		done <- RunPool(poolCtx, PoolConfig{Store: local, Client: client, PoolID: pool.ID, Open: open, PollInterval: 10 * time.Millisecond, HeartbeatInterval: time.Second})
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
	wait("presence", func() (bool, error) { p, e := remote.Presence(ctx, pool.Project); return len(p) == 1, e })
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
	if blockMode {
		wantStatus = "in_progress"
		if err = remote.BlockTask(ctx, pool.Project, task.ID, *detail.Task.OwnerOrigin, "host has no cgo compiler"); err != nil {
			t.Fatal(err)
		}
		if interruption == "block_restart" {
			// Stop before the turn ends, so the slot stays attached to the run.
			stop()
			select {
			case <-done:
				poolStopped = true
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			slots, err := local.WorkerPoolSlots(ctx, pool.ID)
			if err != nil || len(slots) != 1 || slots[0].RunID != first.ID {
				t.Fatalf("slot was not attached to the blocked run at restart: %+v %v", slots, err)
			}
			close(firstRelease)
			poolCtx, stop = context.WithCancel(ctx)
			done = make(chan error, 1)
			poolStopped = false
			go func() {
				done <- RunPool(poolCtx, PoolConfig{Store: local, Client: client, PoolID: pool.ID, Open: open, PollInterval: 10 * time.Millisecond, HeartbeatInterval: time.Second})
			}()
		} else {
			close(firstRelease)
		}
	} else if questionMode {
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
	if priorityMode {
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
		held, err := remote.Task(ctx, pool.Project, task.ID)
		if err != nil || held.Task.OwnerOrigin == nil || held.Task.OwnerOrigin.SessionID != detail.Task.OwnerOrigin.SessionID || !held.Task.Waiting() {
			t.Fatalf("waiting task lost its owner or hold: %+v %v", held, err)
		}
	}
	if interruption == "block_owner_clear" {
		err = remote.BlockTask(ctx, pool.Project, task.ID, *detail.Task.OwnerOrigin, "")
	} else if blockMode {
		_, err = remote.AddTaskComment(ctx, pool.Project, task.ID, "user", "user", "The toolchain is installed now.", nil, nil)
	} else if question != nil {
		_, err = remote.AnswerTaskQuestion(ctx, pool.Project, task.ID, question.ID, "Use main.")
	} else {
		err = client.Enqueue(ctx, pool.Project, first.ConversationID, uuid.NewString(), conversation.Command{Kind: "prompt", Text: "follow up"})
	}
	if err != nil {
		t.Fatal(err)
	}
	if priorityMode {
		poolCtx, stop = context.WithCancel(ctx)
		done = make(chan error, 1)
		poolStopped = false
		go func() {
			done <- RunPool(poolCtx, PoolConfig{Store: local, Client: client, PoolID: pool.ID, Open: open, PollInterval: 10 * time.Millisecond, HeartbeatInterval: time.Second})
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
	startSequence := startSlots[0].ReportSequence
	wait("heartbeat reports", func() (bool, error) {
		slots, e := local.WorkerPoolSlots(ctx, pool.ID)
		if e != nil {
			return false, e
		}
		return len(slots) == 1 && slots[0].ReportSequence >= startSequence+3, nil
	})
	presence, err := remote.Presence(ctx, pool.Project)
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
	if blockMode {
		if err := remote.BlockTask(ctx, pool.Project, task.ID, resumed.Owner, "waiting on the release service"); err != nil {
			t.Fatal(err)
		}
	} else if question != nil {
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
		entries, err := remote.Presence(ctx, pool.Project)
		if err != nil {
			return false, err
		}
		lastPresence = entries
		for _, entry := range entries {
			if entry.Origin.SessionID == resumed.Owner.SessionID && !entry.Busy && entry.AutoAssign && entry.State == "idle" {
				return true, nil
			}
		}
		return false, nil
	})
	if interruption != "" && !questionMode {
		slots, err := local.WorkerPoolSlots(ctx, pool.ID)
		if err != nil || len(slots) != 1 || slots[0].Owner != resumed.Owner {
			t.Fatalf("expected resumed owner in idle slot: %+v %v", slots, err)
		}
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
			done <- RunPool(poolCtx, PoolConfig{Store: local, Client: client, PoolID: pool.ID, Open: open, PollInterval: 10 * time.Millisecond, HeartbeatInterval: time.Second})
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
	remote, err := storage.Open(ctx, filepath.Join(t.TempDir(), "remote.db"))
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
