package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nitecon/amux/auth"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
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

type handoffResponseTransport struct {
	base    http.RoundTripper
	lose    atomic.Bool
	entered chan struct{}
	release chan struct{}
	calls   atomic.Int32
}

func (t *handoffResponseTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := t.base.RoundTrip(request)
	if err != nil || request.Method != http.MethodPost || !strings.HasSuffix(request.URL.Path, "/reassign") {
		return response, err
	}
	t.calls.Add(1)
	if t.lose.CompareAndSwap(true, false) {
		close(t.entered)
		select {
		case <-t.release:
		case <-request.Context().Done():
			response.Body.Close()
			return nil, request.Context().Err()
		}
		response.Body.Close()
		return nil, errors.New("handoff response lost after gateway commit")
	}
	return response, nil
}

type stagedHandoffFixture struct {
	ctx       context.Context
	remote    *storage.Store
	local     *storage.Store
	client    *gatewayclient.Client
	transport *handoffResponseTransport
	task      *storage.Task
	run       *storage.WorkerRun
	source    agent.Origin
	target    agent.Origin
	checkout  string
	request   gatewayclient.TaskHandoffRequest
	reader    *handoffCheckoutReader
}

type idleHandoffSession struct {
	done chan struct{}
	one  sync.Once
}

func (s *idleHandoffSession) Prompt(context.Context, string) (string, error) {
	return "", errors.New("no prompt expected while idle")
}
func (s *idleHandoffSession) ResolvePermission(context.Context, string, string) error { return nil }
func (s *idleHandoffSession) Done() <-chan struct{}                                   { return s.done }
func (s *idleHandoffSession) Err() error                                              { return nil }
func (s *idleHandoffSession) Close() error {
	s.one.Do(func() { close(s.done) })
	return nil
}

func newStagedHandoffFixture(t *testing.T, loseResponse, realCheckout bool) *stagedHandoffFixture {
	t.Helper()
	timeout := 30 * time.Second
	if realCheckout {
		timeout = 90 * time.Second
	}
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	t.Cleanup(cancel)
	repository := "github.com/example/staged-handoff"
	remote, err := openWorkerFixture(ctx, filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = remote.Close() })
	if err := remote.InsertProject(ctx, storage.Project{Ident: "staged", ChannelName: "staged", Kind: "repo", CanonicalRemote: &repository}); err != nil {
		t.Fatal(err)
	}
	handler, err := server.NewHandler(remote, "handoff-secret")
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(handler)
	t.Cleanup(host.Close)
	transport := &handoffResponseTransport{base: http.DefaultTransport, entered: make(chan struct{}), release: make(chan struct{})}
	transport.lose.Store(loseResponse)
	client, err := gatewayclient.New(host.URL, "handoff-secret", &http.Client{Transport: transport})
	if err != nil {
		t.Fatal(err)
	}
	source := agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "codex", OS: "linux"}
	target := agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "claude", OS: "windows"}
	slotIndex := 1
	for _, origin := range []agent.Origin{source, target} {
		if _, err := remote.RegisterTarget(auth.WithEnrolledMachine(ctx, origin.SessionID), "staged", storage.TargetRegistration{Origin: origin, Generation: origin.InstanceID, CanonicalRemote: &repository, Slot: &slotIndex}, time.Now()); err != nil {
			t.Fatal(err)
		}
		if _, err := client.ReportPresence(ctx, storage.PresenceReport{Source: origin.SessionID, Sequence: 1, Agents: []storage.PresenceAgent{{
			ProjectIdent: "staged", Origin: origin, Generation: &origin.InstanceID, AutoAssign: true, ExecutionIdle: true,
		}}}); err != nil {
			t.Fatal(err)
		}
	}
	task, err := remote.InsertTask(ctx, storage.TaskInsert{Project: "staged", Title: "Drain before handoff", Reporter: "test"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := remote.TransitionTask(ctx, "staged", task.ID, "in_progress", &source); err != nil {
		t.Fatal(err)
	}
	thread, err := client.CreateConversation(ctx, "staged", task.ID, source)
	if err != nil || thread.ID != task.ID {
		t.Fatalf("create task thread: %+v %v", thread, err)
	}
	checkout := t.TempDir()
	branch := "amux/" + task.ID
	binding := storage.TaskCheckoutBinding{Repository: repository, Remote: "origin", Branch: branch, Prefix: "amux/", DefaultBranch: "main", Published: true}
	if _, err := client.BindTaskCheckout(ctx, "staged", task.ID, binding, source); err != nil {
		t.Fatal(err)
	}
	var managed string
	var reader *handoffCheckoutReader
	if realCheckout {
		managed = realStagedHandoffCheckout(t, ctx, checkout, binding)
	} else {
		managed = t.TempDir()
		reader = &handoffCheckoutReader{
			resolve: func(_ context.Context, directory string) (projectid.Identity, error) {
				if directory != checkout && directory != managed {
					return projectid.Identity{}, errors.New("unexpected checkout path")
				}
				return projectid.Identity{Directory: directory, Upstream: repository}, nil
			},
			managed: func(_ context.Context, directory string) bool { return directory == managed },
		}
		client = client.WithPublishedCheckoutVerifier(func(_ context.Context, directory, repo, remote, ref string) (string, error) {
			if directory != managed || repo != binding.Repository || remote != binding.Remote || ref != binding.Branch {
				return "", errors.New("handoff verified the wrong checkout or branch")
			}
			return strings.Repeat("a", 40), nil
		})
	}
	preview, err := client.PreviewTaskHandoff(ctx, "staged", task.ID, storage.TaskMachineTarget{MachineID: target.SessionID, Provider: target.Provider}, managed, "Finish this work on Windows.", source)
	if err != nil {
		t.Fatal(err)
	}
	preview.Proof.Confirmed = true
	local, err := openWorkerFixture(ctx, filepath.Join(t.TempDir(), "worker.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = local.Close() })
	run := storage.WorkerRun{ID: uuid.NewString(), Server: host.URL, Project: "staged", ConversationID: task.ID,
		Directory: checkout, Owner: source, ThreadGeneration: thread.Generation}
	if err := local.SaveWorkerRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	if _, err := local.QueueWorkerEvent(ctx, run.ID, conversation.Event{Kind: "session_ready", SessionID: "native-source"}); err != nil {
		t.Fatal(err)
	}
	requestBytes, _ := json.Marshal(*preview)
	if err := local.StageWorkerHandoff(ctx, run.ID, source, thread.Generation, preview.Proof.OperationID, managed, requestBytes); err != nil {
		t.Fatal(err)
	}
	if _, err := local.QueueWorkerEvent(ctx, run.ID, conversation.Event{Kind: "text_delta", SessionID: "native-source", Text: "final provider output after staging"}); err != nil {
		t.Fatal(err)
	}
	saved, err := local.WorkerRun(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	return &stagedHandoffFixture{ctx: ctx, remote: remote, local: local, client: client, transport: transport,
		task: task, run: saved, source: source, target: target, checkout: managed, request: *preview, reader: reader}
}

func realStagedHandoffCheckout(t *testing.T, ctx context.Context, checkout string, binding storage.TaskCheckoutBinding) string {
	t.Helper()
	origin := t.TempDir()
	git := func(directory string, args ...string) {
		t.Helper()
		command := exec.CommandContext(ctx, "git", append([]string{"-C", directory}, args...)...)
		data, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, data)
		}
	}
	git(origin, "init", "--bare", "--initial-branch=main")
	git(checkout, "init", "--initial-branch=main")
	git(checkout, "config", "url."+filepath.ToSlash(origin)+".insteadOf", "https://"+binding.Repository)
	git(checkout, "remote", "add", "origin", "https://"+binding.Repository)
	git(checkout, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-m", "base")
	git(checkout, "push", "origin", "main")
	git(checkout, "checkout", "-b", binding.Branch)
	git(checkout, "push", "--set-upstream", "origin", binding.Branch)
	git(checkout, "checkout", "main")
	managed := filepath.Join(t.TempDir(), "task-worktree")
	checkoutLease, err := worktrees.New(checkout).EnsureTaskCheckout(ctx, worktrees.TaskCheckoutRequest{Path: managed,
		Branch: binding.Branch, BaseBranch: "main", Published: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := checkoutLease.Close(); err != nil {
		t.Fatal(err)
	}
	resolved, err := projectid.ResolveCheckout(ctx, managed)
	if err != nil {
		t.Fatal(err)
	}
	return resolved.Directory
}

func TestStagedWorkerHandoffDrainsConcurrentOutputBeforeConfirmAndReplaysLostResponse(t *testing.T) {
	tests := []struct {
		name         string
		realCheckout bool
	}{{name: "fake checkout"}, {name: "real published worktree", realCheckout: true}}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.realCheckout && os.Getenv("AMUX_INTEGRATION") != "1" {
				t.Skip("set AMUX_INTEGRATION=1 to exercise real Git")
			}
			testStagedHandoffDrain(t, tt.realCheckout)
		})
	}
}

func testStagedHandoffDrain(t *testing.T, realCheckout bool) {
	t.Helper()
	f := newStagedHandoffFixture(t, true, realCheckout)
	staged, err := f.local.WorkerHandoff(f.ctx, f.run.ID)
	if err != nil || staged == nil {
		t.Fatalf("staged handoff: %+v %v", staged, err)
	}
	done := make(chan error, 1)
	stopped := make(chan struct{})
	release := sync.OnceFunc(func() { close(f.transport.release) })
	t.Cleanup(func() {
		release()
		<-stopped
	})
	go func() {
		defer close(stopped)
		finished, err := finishStagedHandoff(f.ctx, Config{Store: f.local, Client: f.client, handoffCheckout: f.reader}, f.run, staged, false)
		if err == nil && !finished {
			err = errors.New("handoff was not finalized")
		}
		done <- err
	}()
	select {
	case <-f.transport.entered:
	case err := <-done:
		t.Fatalf("handoff finalizer ended before gateway confirmation: %v", err)
	case <-f.ctx.Done():
		t.Fatal("handoff confirm did not reach the gateway")
	}
	if _, err := f.local.QueueWorkerEvent(f.ctx, f.run.ID, conversation.Event{Kind: "text_delta", SessionID: "native-source", Text: "arrived after drain fence"}); !errors.Is(err, storage.ErrWorkerHandoffFrozen) {
		t.Fatalf("concurrent post-fence event was accepted: %v", err)
	}
	release()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-f.ctx.Done():
		t.Fatal("handoff retry did not complete")
	}
	if f.transport.calls.Load() != 2 {
		t.Fatalf("confirm attempts=%d, want one lost response plus idempotent replay", f.transport.calls.Load())
	}
	if outbox, err := f.local.WorkerOutbox(f.ctx, f.run.ID, 100); err != nil || len(outbox) != 0 {
		t.Fatalf("source outbox remains: %+v %v", outbox, err)
	}
	task, err := f.client.Task(f.ctx, "staged", f.task.ID)
	if err != nil || task.Handoff == nil || task.Handoff.OperationID != f.request.Proof.OperationID || !gatewayclient.TaskAssignedTo(task, f.request.Target) {
		t.Fatalf("authoritative handoff: %+v %v", task, err)
	}
	events, err := f.remote.ConversationEvents(f.ctx, "staged", f.task.ID, 0, 20)
	if err != nil {
		t.Fatal(err)
	}
	var finalFound bool
	for _, event := range events {
		finalFound = finalFound || event.Event.Text == "final provider output after staging"
	}
	if !finalFound {
		t.Fatalf("staged turn output missing from gateway transcript: %+v", events)
	}
}

func TestStagedHandoffYieldsToIndependentOwnershipTransfer(t *testing.T) {
	f := newStagedHandoffFixture(t, false, false)
	if err := f.remote.SetPluginEnabled(f.ctx, "reclaim", true); err != nil {
		t.Fatal(err)
	}
	events := append(storage.RouterPresenceEventDefinitions(), controllers.ClockDefinition(), controllers.ClientHeartbeatDefinition())
	events = append(events, controllers.NotificationEventDefinitions()...)
	registry, err := fism.NewRegistry(events, nil)
	if err != nil {
		t.Fatal(err)
	}
	base := time.Now().UTC().Truncate(time.Millisecond)
	for _, minutes := range []int{5, 10, 15, 20} {
		at := base.Add(time.Duration(minutes) * time.Minute)
		if err := f.remote.ReconcileRouterProgress(f.ctx, registry, fism.Event{
			UID: uuid.NewString(), ID: "clock.tick", Version: 1, EmittedAt: at.UnixMilli(), Payload: json.RawMessage(`{}`),
		}); err != nil {
			t.Fatal(err)
		}
	}
	forced, err := f.client.Task(f.ctx, "staged", f.task.ID)
	if err != nil || forced.OwnerOrigin != nil || forced.Handoff == nil || !forced.Handoff.Forced {
		t.Fatalf("task was not forcibly requeued: %+v %v", forced, err)
	}
	staged, err := f.local.WorkerHandoff(f.ctx, f.run.ID)
	if err != nil || staged == nil {
		t.Fatalf("staged handoff: %+v %v", staged, err)
	}
	done, err := finishStagedHandoff(f.ctx, Config{Store: f.local, Client: f.client, handoffCheckout: f.reader}, f.run, staged, false)
	if err != nil || !done {
		t.Fatalf("stale source was not settled after independent transfer: done=%v err=%v", done, err)
	}
	if outbox, err := f.local.WorkerOutbox(f.ctx, f.run.ID, 100); err != nil || len(outbox) != 0 {
		t.Fatalf("verified fenced source outbox remains: %+v %v", outbox, err)
	}
}

func TestRunRecoversConfirmedStagedHandoffBeforeProviderResume(t *testing.T) {
	f := newStagedHandoffFixture(t, false, false)
	if _, err := f.local.BeginWorkerHandoffDrain(f.ctx, f.run.ID, f.source, f.run.ThreadGeneration, f.request.Proof.OperationID); err != nil {
		t.Fatal(err)
	}
	if err := Flush(f.ctx, f.local, f.client, f.run.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.client.ConfirmTaskHandoff(f.ctx, "staged", f.task.ID, f.checkout, f.request, f.source); err != nil {
		t.Fatal(err)
	}
	// Simulate a crash after the gateway committed but before the local terminal
	// fence was written. Run must replay the same receipt without opening a
	// provider or requiring a checkout already adopted by the recipient.
	if err := Run(f.ctx, Config{Store: f.local, Client: f.client, RunID: f.run.ID, handoffCheckout: f.reader,
		Open: func(context.Context, storage.WorkerRun, conversation.Sink) (providers.Session, error) {
			return nil, errors.New("provider must not reopen after handoff")
		}}); err != nil {
		t.Fatal(err)
	}
	state, err := f.local.WorkerHandoff(f.ctx, f.run.ID)
	if err != nil || state == nil || state.State != storage.WorkerHandoffCompleted {
		t.Fatalf("recovered handoff state: %+v %v", state, err)
	}
}

func TestRunFinalizesStagedHandoffBeforeOpeningProvider(t *testing.T) {
	f := newStagedHandoffFixture(t, false, false)
	if err := Run(f.ctx, Config{Store: f.local, Client: f.client, RunID: f.run.ID, handoffCheckout: f.reader,
		Open: func(context.Context, storage.WorkerRun, conversation.Sink) (providers.Session, error) {
			return nil, errors.New("provider must not reopen while a staged handoff is pending")
		}}); err != nil {
		t.Fatal(err)
	}
	state, err := f.local.WorkerHandoff(f.ctx, f.run.ID)
	if err != nil || state == nil || state.State != storage.WorkerHandoffCompleted {
		t.Fatalf("recovered handoff state: %+v %v", state, err)
	}
	if outbox, err := f.local.WorkerOutbox(f.ctx, f.run.ID, 100); err != nil || len(outbox) != 0 {
		t.Fatalf("startup recovery left local output pending: %+v %v", outbox, err)
	}
	task, err := f.client.Task(f.ctx, "staged", f.task.ID)
	if err != nil || task.Handoff == nil || task.Handoff.OperationID != f.request.Proof.OperationID || !gatewayclient.TaskAssignedTo(task, f.request.Target) {
		t.Fatalf("startup recovery did not transfer ownership: %+v %v", task, err)
	}
	events, err := f.remote.ConversationEvents(f.ctx, "staged", f.task.ID, 0, 20)
	if err != nil {
		t.Fatal(err)
	}
	var finalFound bool
	for _, event := range events {
		finalFound = finalFound || event.Event.Text == "final provider output after staging"
	}
	if !finalFound {
		t.Fatalf("startup recovery omitted final source output: %+v", events)
	}
}

type competingHandoffTransport struct {
	mu             sync.Mutex
	beforeReassign func(context.Context) error
}

func (t *competingHandoffTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.Method == http.MethodPost && strings.HasSuffix(request.URL.Path, "/reassign") {
		t.mu.Lock()
		fn := t.beforeReassign
		t.beforeReassign = nil
		t.mu.Unlock()
		if fn != nil {
			if err := fn(request.Context()); err != nil {
				return nil, err
			}
		}
	}
	return http.DefaultTransport.RoundTrip(request)
}

func TestRunObservesIdleHandoffStagedThroughSecondJournalHandle(t *testing.T) {
	testRunIdleHandoff(t, false)
}

func TestRunCompetingHandoffDoesNotPublishAfterOwnershipLost(t *testing.T) {
	testRunIdleHandoff(t, true)
}

func testRunIdleHandoff(t *testing.T, competing bool) {
	setupCtx := t.Context()
	realGit := os.Getenv("AMUX_INTEGRATION") == "1"
	// The isolated home also isolates the default worktree directory.
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", os.Getenv("HOME"))
	transport := &competingHandoffTransport{}
	remote, local, client, host, pool, slot := poolRegistrationFixture(t, setupCtx, "github.com/example/native-pool", realGit, transport)
	defer remote.Close()
	defer local.Close()
	defer host.Close()
	defer host.Config.Handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	var checkouts taskCheckoutOps
	var reader *handoffCheckoutReader
	resolve := presenceCheckoutResolver(projectid.ResolveCheckout)
	if !realGit {
		fixture := newWorkerCheckoutFixture(t, nil, map[string]bool{pool.Directory: false})
		checkouts = fixture.ops()
		resolve = checkouts.resolveCheckout
		reader = &handoffCheckoutReader{resolve: resolve, managed: fixture.isManaged}
		client = client.WithPublishedCheckoutVerifier(func(ctx context.Context, directory, repository, remote, branch string) (string, error) {
			path, err := projectid.CanonicalDirectory(directory)
			if err != nil {
				return "", err
			}
			fixture.mu.Lock()
			defer fixture.mu.Unlock()
			request, ok := fixture.managed[path]
			if !ok || branch != request.Branch || repository != poolFixtureUpstream || remote != "origin" {
				return "", fmt.Errorf("verified the wrong checkout or branch: %s, %s", directory, branch)
			}
			return strings.Repeat("a", 40), ctx.Err()
		})
	} else {
		origin := t.TempDir()
		runGit(t, origin, "init", "--bare", "--initial-branch=main")
		runGit(t, pool.Directory, "symbolic-ref", "HEAD", "refs/heads/main")
		runGit(t, pool.Directory, "config", "url."+filepath.ToSlash(origin)+".insteadOf", "git@github.com:example/native-pool.git")
		runGit(t, pool.Directory, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-m", "initial")
		runGit(t, pool.Directory, "push", "origin", "main")
	}
	target := agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "claude", OS: "windows"}
	repository := "github.com/example/native-pool"
	slotIndex := 1
	if _, err := remote.RegisterTarget(auth.WithEnrolledMachine(setupCtx, target.SessionID), pool.Project, storage.TargetRegistration{Origin: target, Generation: target.InstanceID, CanonicalRemote: &repository, Slot: &slotIndex}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := client.ReportPresence(setupCtx, storage.PresenceReport{Source: target.SessionID, Sequence: 1, Agents: []storage.PresenceAgent{{
		ProjectIdent: pool.Project, Origin: target, Generation: &target.InstanceID, AutoAssign: true, ExecutionIdle: true,
	}}}); err != nil {
		t.Fatal(err)
	}
	task, err := remote.InsertTask(setupCtx, storage.TaskInsert{Project: pool.Project, Title: "handoff while idle", Reporter: "test"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := remote.TransitionTask(setupCtx, pool.Project, task.ID, "in_progress", &slot.Owner); err != nil {
		t.Fatal(err)
	}
	thread, err := client.CreateConversation(setupCtx, pool.Project, task.ID, slot.Owner)
	if err != nil {
		t.Fatal(err)
	}
	run := storage.WorkerRun{ID: uuid.NewString(), Server: host.URL, Project: pool.Project, ConversationID: thread.ID,
		Directory: pool.Directory, Owner: slot.Owner, ThreadGeneration: thread.Generation}
	if err := local.SaveWorkerRun(setupCtx, run); err != nil {
		t.Fatal(err)
	}
	// Checkout preparation and handoff publication each spawn Git processes.
	runCtx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	opened := make(chan storage.WorkerRun, 1)
	done := make(chan error, 1)
	go func() {
		done <- Run(runCtx, Config{Store: local, Client: client, RunID: run.ID, taskCheckouts: checkouts, handoffCheckout: reader, Open: func(_ context.Context, current storage.WorkerRun, _ conversation.Sink) (providers.Session, error) {
			opened <- current
			return &idleHandoffSession{done: make(chan struct{})}, nil
		}})
	}()
	var current storage.WorkerRun
	select {
	case current = <-opened:
	case <-runCtx.Done():
		t.Fatal("worker did not reach idle provider session")
	}
	request, err := client.PreviewTaskHandoff(runCtx, pool.Project, task.ID, storage.TaskMachineTarget{MachineID: target.SessionID, Provider: target.Provider}, current.Directory, "continue on Windows", current.Owner)
	if err != nil {
		t.Fatal(err)
	}
	request.Proof.Confirmed = true
	if competing {
		transport.mu.Lock()
		transport.beforeReassign = func(ctx context.Context) error {
			_, err := remote.AssignTaskFromUser(ctx, pool.Project, task.ID, request.Target, time.Now())
			return err
		}
		transport.mu.Unlock()
	}
	acceptance, err := stageTaskHandoff(runCtx, client, HandoffBinding{JournalPath: current.JournalPath, RunID: current.ID,
		Project: current.Project, ConversationID: current.ConversationID, Directory: current.Directory, Owner: current.Owner}, task.ID, *request, resolve)
	if err != nil || acceptance == nil || acceptance.Status != "accepted_pending" {
		t.Fatalf("stage through independent CLI/MCP-style handle: %+v %v", acceptance, err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-runCtx.Done():
		t.Fatal("idle worker did not observe externally staged handoff")
	}
	if competing {
		outbox, err := local.WorkerOutbox(runCtx, current.ID, 100)
		if err != nil || len(outbox) != 0 {
			t.Fatalf("fenced outbox: %+v %v", outbox, err)
		}
		final, err := client.Task(runCtx, pool.Project, task.ID)
		if err != nil || final.OwnerOrigin != nil || !gatewayclient.TaskAssignedTo(final, request.Target) || final.Handoff != nil {
			t.Fatalf("competing owner: %+v %v", final, err)
		}
		return
	}
	saved, err := local.WorkerHandoff(runCtx, current.ID)
	if err != nil || saved == nil || saved.State != storage.WorkerHandoffCompleted {
		t.Fatalf("idle handoff state: %+v %v", saved, err)
	}
	final, err := client.Task(runCtx, pool.Project, task.ID)
	if err != nil || !gatewayclient.TaskAssignedTo(final, request.Target) || final.Handoff == nil || final.Handoff.OperationID != request.Proof.OperationID {
		t.Fatalf("idle worker did not confirm transfer: %+v %v", final, err)
	}
}
