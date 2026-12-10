package desktop

import (
	"context"
	"fmt"
	"net/http"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/conversation"
	"github.com/nitecon/amux/identity/agent"
	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/providers"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker"
)

type transcriptFixtureSession struct {
	sink conversation.Sink
	done chan struct{}
}

func (s *transcriptFixtureSession) Done() <-chan struct{}                                 { return s.done }
func (*transcriptFixtureSession) Err() error                                              { return nil }
func (*transcriptFixtureSession) ResolvePermission(context.Context, string, string) error { return nil }
func (s *transcriptFixtureSession) Close() error                                          { close(s.done); return nil }
func (s *transcriptFixtureSession) Prompt(ctx context.Context, _ string) (string, error) {
	for _, text := range []string{"Local ", "reply"} {
		if err := s.sink(ctx, conversation.Event{Kind: "text_delta", SessionID: "fixture-native", MessageID: "reply", Text: text}); err != nil {
			return "", err
		}
	}
	return "", nil
}

type automaticFixtureSession struct{ *transcriptFixtureSession }

func (s *automaticFixtureSession) Prompt(ctx context.Context, text string) (string, error) {
	result, err := s.transcriptFixtureSession.Prompt(ctx, text)
	if err == nil {
		err = s.sink(ctx, conversation.Event{Kind: "turn_completed", SessionID: "fixture-native"})
	}
	return result, err
}

func TestAutomaticWorkerRegistersAndAppendsAssignedTask(t *testing.T) {
	started := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var streams, adoptionRequests, opens atomic.Int32
	manager, local, remote, client, _ := workerManagerFixture(t, func(ctx context.Context, run storage.WorkerRun, sink conversation.Sink) (providers.Session, error) {
		opens.Add(1)
		if run.Owner.Provider != "codex" {
			t.Errorf("opened unexpected provider %q", run.Owner.Provider)
		}
		if err := sink(ctx, conversation.Event{Kind: "session_ready", SessionID: "fixture-native"}); err != nil {
			return nil, err
		}
		return &automaticFixtureSession{&transcriptFixtureSession{sink: sink, done: make(chan struct{})}}, nil
	}, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/v1/tasks/stream" {
			streams.Add(1)
		}
		if strings.HasSuffix(r.URL.Path, "/worker-assignment") {
			adoptionRequests.Add(1)
		}
		return false
	})
	deadline, _ := ctx.Deadline()
	t.Logf("fixture setup took %s; budget remaining %s", time.Since(started), time.Until(deadline))
	checkout := t.TempDir()
	if output, err := exec.Command("git", "-C", checkout, "init", "--quiet").CombinedOutput(); err != nil {
		t.Fatalf("initialize fixture checkout: %v: %s", err, output)
	}
	manager.useTaskStream = true
	streamCtx, disconnect := context.WithCancel(ctx)
	defer disconnect()
	if err := manager.Start(streamCtx); err != nil {
		t.Fatal(err)
	}
	updates := make(chan []automaticWorkerScope, 1)
	updates <- []automaticWorkerScope{{storage.ProjectOverview{Project: storage.Project{Ident: "demo", Kind: "adhoc"}}, checkout}}
	var lastStatus atomic.Value
	lastStatus.Store("")
	done := make(chan struct{})
	go func() {
		defer close(done)
		manager.runAutomaticWorkers(ctx, updates, func(status string) { lastStatus.Store(status) }, func(_ context.Context, provider, _ string) bool {
			return provider == "codex" || provider == "antigravity"
		})
	}()
	defer func() { cancel(); <-done }()
	var target storage.RegisteredTargetIdentity
	waitFor := func(phase string, condition func() bool) {
		t.Helper()
		phaseStarted := time.Now()
		defer func() {
			t.Logf("phase %s took %s; elapsed %s; budget remaining %s", phase, time.Since(phaseStarted), time.Since(started), time.Until(deadline))
		}()
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for !condition() {
			select {
			case <-ticker.C:
			case <-ctx.Done():
				t.Fatalf("timed out waiting for automatic agent workflow (%s; last status: %q)", phase, lastStatus.Load())
			}
		}
	}
	waitFor("worker registration", func() bool {
		targets, err := client.Targets(ctx, "demo")
		if err != nil || len(targets) != 2 {
			return false
		}
		for _, registered := range targets {
			name := agent.DisplayName(registered.Target.Origin)
			if registered.DisplayName == nil || *registered.DisplayName != name || !strings.Contains(name, " - ") {
				t.Fatalf("agent registration omitted identity name: %+v", registered.DisplayName)
			}
			if registered.Target.Origin.Provider == "codex" {
				target = registered.Target
			}
			if registered.Target.Origin.Provider == "claude" {
				t.Fatal("unavailable Claude provider was registered")
			}
		}
		return target.Origin.SessionID != ""
	})
	waitFor("initial task stream connection", func() bool { return streams.Load() >= 1 })
	if streams.Load() != 1 {
		t.Fatalf("task stream connections: %d, want 1", streams.Load())
	}
	// Wait beyond the legacy two-second polling interval.
	time.Sleep(2200 * time.Millisecond)
	if got := adoptionRequests.Load(); got != 0 {
		t.Fatalf("idle assignment requests: %d, want 0", got)
	}
	task, err := remote.InsertTask(ctx, storage.TaskInsert{Project: "demo", Title: "Assigned fixture task", Reporter: "test"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	waitFor("consumer cursor advance", func() bool {
		_, cursor, err := local.WorkerTaskConsumer(ctx, client.Endpoint())
		return err == nil && cursor > 0
	})
	disconnect()
	<-manager.taskStreamDone
	// The gateway releases the consumer lease asynchronously; reconnecting
	// before then is rejected and retried, which would add a connection.
	waitFor("consumer lease release", func() bool {
		statuses, err := remote.TaskConsumerStatuses(ctx)
		if err != nil {
			return false
		}
		for _, status := range statuses {
			if status.Connected {
				return false
			}
		}
		return true
	})
	if _, err := remote.AssignTaskFromUser(ctx, "demo", task.ID, target, time.Now()); err != nil {
		t.Fatal(err)
	}
	reconnectDone := make(chan struct{})
	go func() {
		defer close(reconnectDone)
		worker.WatchAssignments(ctx, local, client)
	}()
	defer func() { cancel(); <-reconnectDone }()
	waitFor("server task transcript", func() bool {
		events, err := client.ConversationEvents(ctx, "demo", task.ID, 0, 100)
		if err != nil {
			return false
		}
		var reply strings.Builder
		var prompt bool
		for _, entry := range events {
			if entry.Event.Kind == "user_message" && strings.Contains(entry.Event.Text, "Assigned fixture task") {
				prompt = true
			}
			if entry.Event.Kind == "text_delta" {
				reply.WriteString(entry.Event.Text)
			}
		}
		return prompt && strings.Contains(reply.String(), "Local reply")
	})
	if got := streams.Load(); got != 2 {
		t.Fatalf("task stream connections after reconnect: %d, want 2", got)
	}
	if got := opens.Load(); got != 1 {
		t.Fatalf("provider opened %d times, want 1", got)
	}
}

func TestAssignmentStreamBootstrapsAlreadyOwnedTasks(t *testing.T) {
	started := time.Now()
	ctx := t.Context()
	manager, local, remote, client, _ := workerManagerFixture(t, nil)
	pool, err := manager.automaticPool(ctx, uuid.NewString(), "demo", t.TempDir(), "codex")
	if err != nil {
		t.Fatal(err)
	}
	slots, err := local.WorkerPoolSlots(ctx, pool.ID)
	if err != nil {
		t.Fatal(err)
	}
	owner := slots[0].Owner
	task, err := remote.InsertTask(ctx, storage.TaskInsert{Project: "demo", Title: "Already assigned", Reporter: "test"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := remote.TransitionTask(ctx, "demo", task.ID, "in_progress", &owner); err != nil {
		t.Fatal(err)
	}
	t.Logf("assignment fixture setup took %s", time.Since(started))
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	deadline, _ := ctx.Deadline()
	actionStarted := time.Now()
	defer func() {
		t.Logf("assignment action elapsed %s; budget remaining %s", time.Since(actionStarted), time.Until(deadline))
	}()
	manager.useTaskStream = true
	if err := manager.Start(ctx); err != nil {
		t.Fatal(err)
	}
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		pending, err := local.PendingWorkerTask(ctx, client.Endpoint(), "demo", owner)
		if err != nil {
			t.Fatal(err)
		}
		if pending.TaskID == task.ID {
			return
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatal("current assignment was skipped at the stream boundary")
		}
	}
}

func TestAutomaticWorkersRetryTransientCheckoutTimeout(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	origRetry := automaticWorkerRetryInterval
	origResolve := resolveAutomaticCheckout
	origRunPool := runAutomaticPool
	automaticWorkerRetryInterval = 50 * time.Millisecond
	defer func() {
		automaticWorkerRetryInterval = origRetry
		resolveAutomaticCheckout = origResolve
		runAutomaticPool = origRunPool
	}()

	checkout := t.TempDir()
	if output, err := exec.Command("git", "-C", checkout, "init", "--quiet").CombinedOutput(); err != nil {
		t.Fatalf("initialize fixture checkout: %v: %s", err, output)
	}
	resolved, err := projectid.ResolveCheckout(ctx, checkout)
	if err != nil {
		t.Fatal(err)
	}

	var attempts, poolStarts atomic.Int32
	resolveAutomaticCheckout = func(ctx context.Context, directory string) (projectid.Identity, error) {
		n := attempts.Add(1)
		if n == 1 || n == 3 {
			return projectid.Identity{}, fmt.Errorf("inspect Git checkout: %w", context.DeadlineExceeded)
		}
		return resolved, nil
	}
	drainCh := make(chan (<-chan struct{}), 2)
	runAutomaticPool = func(ctx context.Context, config worker.PoolConfig) error {
		poolStarts.Add(1)
		select {
		case drainCh <- config.Drain:
		default:
		}
		return worker.RunPool(ctx, config)
	}

	manager, _, _, client, _ := workerManagerFixture(t, nil)
	scope := []automaticWorkerScope{{storage.ProjectOverview{Project: storage.Project{Ident: "demo", Kind: "adhoc"}}, checkout}}
	updates := make(chan []automaticWorkerScope, 1)
	updates <- scope
	done := make(chan struct{})
	go func() {
		defer close(done)
		manager.runAutomaticWorkers(ctx, updates, func(string) {}, func(_ context.Context, provider, _ string) bool {
			return provider == "codex"
		})
	}()
	defer func() { cancel(); <-done }()

	waitFor := func(phase string, condition func() bool) {
		t.Helper()
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for !condition() {
			select {
			case <-ticker.C:
			case <-ctx.Done():
				t.Fatalf("timed out waiting for %s (attempts=%d)", phase, attempts.Load())
			}
		}
	}

	var initial storage.RegisteredTargetIdentity
	waitFor("worker registration after transient timeout", func() bool {
		targets, err := client.Targets(ctx, "demo")
		if err != nil || len(targets) != 1 {
			return false
		}
		initial = targets[0].Target
		return initial.Origin.SessionID != ""
	})
	if attempts.Load() < 2 {
		t.Fatalf("checkout resolution attempts = %d, want >= 2", attempts.Load())
	}
	workerDrain := <-drainCh

	// Trigger another pass that hits a transient checkout timeout and ensure
	// the running worker is preserved instead of drained and restarted.
	updates <- scope
	waitFor("recovery pass after mid-flight transient timeout", func() bool {
		return attempts.Load() >= 4
	})
	if got := poolStarts.Load(); got != 1 {
		t.Fatalf("worker pool starts after transient timeout = %d, want 1", got)
	}
	select {
	case <-workerDrain:
		t.Fatal("worker drain channel was closed during transient checkout timeout")
	default:
	}
	targets, err := client.Targets(ctx, "demo")
	if err != nil || len(targets) != 1 {
		t.Fatalf("targets after transient timeout = %+v, err=%v", targets, err)
	}
	if targets[0].Target.Origin != initial.Origin {
		t.Fatalf("worker restarted after transient timeout: got %+v, want %+v", targets[0].Target.Origin, initial.Origin)
	}
}

func TestAutomaticWorkersKeepSteadyIntervalOnPersistentErrors(t *testing.T) {
	t.Run("persistent automaticPool error", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		origRetry := automaticWorkerRetryInterval
		origSteady := automaticWorkerSteadyInterval
		origResolve := resolveAutomaticCheckout
		automaticWorkerRetryInterval = 20 * time.Millisecond
		automaticWorkerSteadyInterval = 5 * time.Second
		defer func() {
			automaticWorkerRetryInterval = origRetry
			automaticWorkerSteadyInterval = origSteady
			resolveAutomaticCheckout = origResolve
		}()

		oldCheckout, movedCheckout := t.TempDir(), t.TempDir()
		manager, _, _, client, _ := workerManagerFixture(t, nil)
		id := automaticWorkerID(client.Endpoint(), "demo", "codex")
		if _, err := manager.automaticPool(ctx, id, "demo", oldCheckout, "codex"); err != nil {
			t.Fatal(err)
		}

		var attempts, reports atomic.Int32
		resolveAutomaticCheckout = func(_ context.Context, directory string) (projectid.Identity, error) {
			attempts.Add(1)
			return projectid.Identity{Directory: directory}, nil
		}
		var lastStatus atomic.Value
		lastStatus.Store("")

		updates := make(chan []automaticWorkerScope, 1)
		updates <- []automaticWorkerScope{{storage.ProjectOverview{Project: storage.Project{Ident: "demo", Kind: "adhoc"}}, movedCheckout}}
		done := make(chan struct{})
		go func() {
			defer close(done)
			manager.runAutomaticWorkers(ctx, updates, func(status string) {
				lastStatus.Store(status)
				reports.Add(1)
			}, func(_ context.Context, provider, _ string) bool {
				return provider == "codex"
			})
		}()
		defer func() { cancel(); <-done }()

		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for reports.Load() < 1 {
			select {
			case <-ticker.C:
			case <-ctx.Done():
				t.Fatalf("timed out waiting for persistent pool error status (attempts=%d)", attempts.Load())
			}
		}
		if status := lastStatus.Load().(string); !strings.Contains(status, "has moved") {
			t.Fatalf("status = %q, want moved-checkout error", status)
		}

		time.Sleep(150 * time.Millisecond)
		if got := attempts.Load(); got != 1 {
			t.Fatalf("checkout attempts during steady interval = %d, want 1", got)
		}
		if got := reports.Load(); got != 1 {
			t.Fatalf("status reports during steady interval = %d, want 1", got)
		}
	})

	t.Run("persistent worker run error", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		origRetry := automaticWorkerRetryInterval
		origSteady := automaticWorkerSteadyInterval
		origResolve := resolveAutomaticCheckout
		origRunPool := runAutomaticPool
		automaticWorkerRetryInterval = 20 * time.Millisecond
		automaticWorkerSteadyInterval = 5 * time.Second
		defer func() {
			automaticWorkerRetryInterval = origRetry
			automaticWorkerSteadyInterval = origSteady
			resolveAutomaticCheckout = origResolve
			runAutomaticPool = origRunPool
		}()

		checkout := t.TempDir()
		manager, _, _, _, _ := workerManagerFixture(t, nil)

		var attempts, poolStarts, reports atomic.Int32
		resolveAutomaticCheckout = func(_ context.Context, directory string) (projectid.Identity, error) {
			attempts.Add(1)
			return projectid.Identity{Directory: directory}, nil
		}
		runAutomaticPool = func(_ context.Context, _ worker.PoolConfig) error {
			poolStarts.Add(1)
			return fmt.Errorf("persistent worker failure")
		}
		var lastStatus atomic.Value
		lastStatus.Store("")

		scope := []automaticWorkerScope{{storage.ProjectOverview{Project: storage.Project{Ident: "demo", Kind: "adhoc"}}, checkout}}
		updates := make(chan []automaticWorkerScope, 1)
		updates <- scope
		done := make(chan struct{})
		go func() {
			defer close(done)
			manager.runAutomaticWorkers(ctx, updates, func(status string) {
				lastStatus.Store(status)
				reports.Add(1)
			}, func(_ context.Context, provider, _ string) bool {
				return provider == "codex"
			})
		}()
		defer func() { cancel(); <-done }()

		waitFor := func(phase string, condition func() bool) {
			t.Helper()
			ticker := time.NewTicker(10 * time.Millisecond)
			defer ticker.Stop()
			for !condition() {
				select {
				case <-ticker.C:
				case <-ctx.Done():
					t.Fatalf("timed out waiting for %s (attempts=%d, starts=%d, reports=%d, status=%q)",
						phase, attempts.Load(), poolStarts.Load(), reports.Load(), lastStatus.Load())
				}
			}
		}

		waitFor("initial worker pass", func() bool {
			return reports.Load() >= 1 && poolStarts.Load() >= 1
		})
		waitFor("reaped persistent worker error", func() bool {
			if strings.Contains(lastStatus.Load().(string), "persistent worker failure") {
				return true
			}
			prev := reports.Load()
			updates <- scope
			waitFor("pass after update", func() bool { return reports.Load() > prev })
			return strings.Contains(lastStatus.Load().(string), "persistent worker failure")
		})

		afterAttempts := attempts.Load()
		afterStarts := poolStarts.Load()
		afterReports := reports.Load()

		time.Sleep(150 * time.Millisecond)
		if got := attempts.Load(); got != afterAttempts {
			t.Fatalf("checkout attempts during steady interval = %d, want %d", got, afterAttempts)
		}
		if got := poolStarts.Load(); got != afterStarts {
			t.Fatalf("worker starts during steady interval = %d, want %d", got, afterStarts)
		}
		if got := reports.Load(); got != afterReports {
			t.Fatalf("status reports during steady interval = %d, want %d", got, afterReports)
		}
	})
}
