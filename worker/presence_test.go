package worker

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode"

	"github.com/google/uuid"
	server "github.com/nitecon/amux/gateway"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/providers"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/conversation"
	"github.com/nitecon/amux/worker/identity/agent"
)

type runPresenceRequest struct {
	Source    string                  `json:"source"`
	Sequence  int64                   `json:"sequence"`
	ClientRun *string                 `json:"client_run"`
	OS        string                  `json:"os"`
	Agents    []storage.PresenceAgent `json:"agents"`
}

type loseRunPresenceAck struct {
	base    http.RoundTripper
	mu      sync.Mutex
	reports []runPresenceRequest
	lose    atomic.Bool
}

func (t *loseRunPresenceAck) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.Method == http.MethodPost && strings.HasSuffix(request.URL.Path, "/worker-presence") {
		var report runPresenceRequest
		forward, body, err := captureRequestBody(request)
		if err != nil {
			return nil, err
		}
		decodeErr := json.Unmarshal(body, &report)
		if decodeErr != nil {
			return nil, decodeErr
		}
		t.mu.Lock()
		t.reports = append(t.reports, report)
		t.mu.Unlock()
		response, err := t.base.RoundTrip(forward)
		if err == nil && t.lose.CompareAndSwap(true, false) {
			response.Body.Close()
			return nil, errors.New("presence acknowledgement lost")
		}
		return response, err
	}
	return t.base.RoundTrip(request)
}

type waitingPresenceSession struct {
	done chan struct{}
	once sync.Once
}

func (s *waitingPresenceSession) Done() <-chan struct{} { return s.done }
func (s *waitingPresenceSession) Err() error            { return nil }
func (s *waitingPresenceSession) Prompt(context.Context, string) (string, error) {
	return "", nil
}
func (s *waitingPresenceSession) ResolvePermission(context.Context, string, string) error {
	return nil
}
func (s *waitingPresenceSession) Close() error {
	s.once.Do(func() { close(s.done) })
	return nil
}

func TestStandaloneWorkerStopsWhenTaskIsReassigned(t *testing.T) {
	remote, local, _, host, pool, slot := poolRegistrationFixture(t, t.Context(), "", false, http.DefaultTransport)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	defer remote.Close()
	defer local.Close()
	defer host.Close()
	defer host.Config.Handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	task, err := remote.InsertTask(ctx, storage.TaskInsert{Project: pool.Project, Title: "reassigned standalone", Reporter: "test"}, nil)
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
	if err := local.SaveWorkerRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	provider := &waitingPresenceSession{done: make(chan struct{})}
	opened := make(chan agent.Origin, 1)
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, Config{Store: local, Client: mustPoolClient(t, host.URL, http.DefaultTransport), RunID: run.ID, AdvertisePresence: true, Open: func(_ context.Context, current storage.WorkerRun, _ conversation.Sink) (providers.Session, error) {
			opened <- current.Owner
			return provider, nil
		}})
	}()
	var owner agent.Origin
	select {
	case owner = <-opened:
	case err := <-done:
		t.Fatalf("worker exited: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if _, err := remote.TransitionTask(ctx, pool.Project, task.ID, "todo", &owner); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("standalone worker did not stop after reassignment")
	}
	select {
	case <-provider.done:
	default:
		t.Fatal("provider was not closed")
	}
}

func TestRunPresenceRetriesLostAckAndOmitsAfterProviderStops(t *testing.T) {
	transport := &loseRunPresenceAck{base: http.DefaultTransport}
	transport.lose.Store(true)
	remote, local, _, host, pool, slot := poolRegistrationFixture(t, t.Context(), "", false, transport)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	defer remote.Close()
	defer local.Close()
	defer host.Close()
	defer host.Config.Handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())

	task, err := remote.InsertTask(ctx, storage.TaskInsert{Project: pool.Project, Title: "selected execution", Reporter: "test"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = remote.TransitionTask(ctx, pool.Project, task.ID, "in_progress", &slot.Owner); err != nil {
		t.Fatal(err)
	}
	conv, err := remote.CreateConversation(ctx, pool.Project, task.ID, &slot.Owner)
	if err != nil {
		t.Fatal(err)
	}
	run := storage.WorkerRun{ID: uuid.NewString(), Server: host.URL, Project: pool.Project, ConversationID: conv.ID, Directory: pool.Directory, Owner: slot.Owner}
	if err = local.SaveWorkerRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	workerCtx, stop := context.WithCancel(ctx)
	client := mustPoolClient(t, host.URL, transport)
	opened := make(chan struct{}, 1)
	done := make(chan error, 1)
	provider := &waitingPresenceSession{done: make(chan struct{})}
	go func() {
		done <- Run(workerCtx, Config{Store: local, Client: client, RunID: run.ID, AdvertisePresence: true, Open: func(context.Context, storage.WorkerRun, conversation.Sink) (providers.Session, error) {
			opened <- struct{}{}
			return provider, nil
		}})
	}()
	defer stop()
	select {
	case <-opened:
	case err := <-done:
		t.Fatalf("worker exited before opening provider: %v", err)
	case <-ctx.Done():
		t.Fatal("provider did not open")
	}
	for {
		transport.mu.Lock()
		count := len(transport.reports)
		transport.mu.Unlock()
		if count >= 2 {
			break
		}
		select {
		case <-time.After(10 * time.Millisecond):
		case <-ctx.Done():
			t.Fatal("lost acknowledgement was not retried")
		}
	}
	transport.mu.Lock()
	first, retried := transport.reports[0], transport.reports[1]
	transport.mu.Unlock()
	if first.Source != "worker:"+run.ID || first.Sequence != 1 || first.ClientRun == nil || *first.ClientRun == "" || first.Source != retried.Source || first.Sequence != retried.Sequence || *first.ClientRun != *retried.ClientRun || len(first.Agents) != 1 {
		t.Fatalf("lost-ack retry changed stable presence body: first=%+v retry=%+v", first, retried)
	}
	agent := first.Agents[0]
	current, err := local.WorkerRun(ctx, run.ID)
	if err != nil || agent.Origin != current.Owner || agent.Generation == nil || *agent.Generation != current.Owner.InstanceID || !agent.Busy || agent.AutoAssign || agent.ReviewContextClear || agent.Goal != nil || agent.LastActivityAt != nil {
		t.Fatalf("selected worker presence=%+v current=%+v err=%v", agent, current, err)
	}
	targets, err := remote.Targets(ctx, pool.Project, time.Now())
	if err != nil || len(targets) != 1 || targets[0].Target.Origin != current.Owner || targets[0].Target.Generation != current.Owner.InstanceID {
		t.Fatalf("registered target did not follow current worker owner: targets=%+v current=%+v err=%v", targets, current.Owner, err)
	}
	stop()
	select {
	case err = <-done:
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("worker shutdown: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("worker did not finish cleanup")
	}
	transport.mu.Lock()
	cleanup := transport.reports[len(transport.reports)-1]
	transport.mu.Unlock()
	if len(cleanup.Agents) != 0 || cleanup.Sequence <= first.Sequence || cleanup.Source != first.Source || *cleanup.ClientRun != *first.ClientRun {
		t.Fatalf("cleanup report=%+v after initial=%+v", cleanup, first)
	}
	detail, err := remote.Task(ctx, pool.Project, task.ID)
	if err != nil || detail.Task.Status != "in_progress" {
		t.Fatalf("presence cleanup released selected work: task=%+v err=%v", detail, err)
	}
}

func TestRunPresenceRejectsWrongCheckoutBeforeProviderOpen(t *testing.T) {
	realGit := os.Getenv("AMUX_INTEGRATION") == "1"
	remote, local, client, host, pool, slot := poolRegistrationFixture(t, t.Context(), "github.com/example/native-pool", realGit, http.DefaultTransport)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	defer remote.Close()
	defer local.Close()
	defer host.Close()
	defer host.Config.Handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())

	task, err := remote.InsertTask(ctx, storage.TaskInsert{Project: pool.Project, Title: "keep selected work", Reporter: "test"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = remote.TransitionTask(ctx, pool.Project, task.ID, "in_progress", &slot.Owner); err != nil {
		t.Fatal(err)
	}
	conv, err := remote.CreateConversation(ctx, pool.Project, task.ID, &slot.Owner)
	if err != nil {
		t.Fatal(err)
	}
	run := storage.WorkerRun{ID: uuid.NewString(), Server: host.URL, Project: pool.Project, ConversationID: conv.ID, Directory: pool.Directory, Owner: slot.Owner}
	if err = local.SaveWorkerRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	var resolve presenceCheckoutResolver
	if realGit {
		runGit(t, pool.Directory, "remote", "set-url", "origin", "git@github.com:example/replacement.git")
	} else {
		resolve = fixturePresenceCheckout("github.com/example/replacement")
	}
	var opened atomic.Int32
	err = Run(ctx, Config{Store: local, Client: client, RunID: run.ID, AdvertisePresence: true, resolvePresenceCheckout: resolve, Open: func(context.Context, storage.WorkerRun, conversation.Sink) (providers.Session, error) {
		opened.Add(1)
		return nil, errors.New("unexpected provider open")
	}})
	var response *gatewayclient.HTTPError
	if !errors.As(err, &response) || response.Status != http.StatusConflict || opened.Load() != 0 {
		t.Fatalf("wrong checkout: err=%v opened=%d", err, opened.Load())
	}
	stored, err := local.WorkerRun(ctx, run.ID)
	if err != nil || stored.Owner.InstanceID == slot.Owner.InstanceID || stored.PresenceSequence < 2 {
		t.Fatalf("cleanup did not use current owner/sequence: run=%+v err=%v", stored, err)
	}
	detail, err := remote.Task(ctx, pool.Project, task.ID)
	if err != nil || detail.Task.Status != "in_progress" || detail.Task.OwnerOrigin == nil || detail.Task.OwnerOrigin.InstanceID != stored.Owner.InstanceID {
		t.Fatalf("wrong checkout released task: task=%+v err=%v", detail, err)
	}
}

func mustPoolClient(t *testing.T, endpoint string, transport http.RoundTripper) *gatewayclient.Client {
	t.Helper()
	client, err := gatewayclient.New(endpoint, "pool-registration-secret", &http.Client{Transport: transport})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func TestPoolPresenceAdvertisesValidOSHostname(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	remote, err := openWorkerFixture(ctx, filepath.Join(t.TempDir(), "remote.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer remote.Close()
	if err := remote.InsertProject(ctx, storage.Project{Ident: "hostname-test", ChannelName: "hostname-test", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	handler, err := server.NewHandler(remote, "hostname-secret")
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(handler)
	defer host.Close()
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	client, err := gatewayclient.New(host.URL, "hostname-secret", nil)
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
	pool, err := local.CreateWorkerPool(ctx, storage.WorkerPool{
		ID: uuid.NewString(), Server: host.URL, Project: "hostname-test", Directory: t.TempDir(),
		Provider: "codex", OS: osName, SlotCount: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	slots, err := local.WorkerPoolSlots(ctx, pool.ID)
	if err != nil || len(slots) != 1 {
		t.Fatalf("slots=%+v err=%v", slots, err)
	}
	if err := poolPresence(ctx, PoolConfig{Store: local, Client: client, PoolID: pool.ID}, *pool, slots[0], false); err != nil {
		t.Fatal(err)
	}
	presence, err := remote.Presence(ctx, pool.Project)
	if err != nil || len(presence) != 1 {
		t.Fatalf("reported presence=%+v err=%v", presence, err)
	}
	hostname, hostErr := os.Hostname()
	hostname = strings.TrimSpace(hostname)
	valid := hostErr == nil && hostname != "" && len(hostname) <= 128 && strings.IndexFunc(hostname, unicode.IsControl) < 0
	if valid && (presence[0].Hostname == nil || *presence[0].Hostname != hostname) {
		t.Fatalf("advertised hostname=%v, want %q", presence[0].Hostname, hostname)
	}
	if !valid && presence[0].Hostname != nil {
		t.Fatalf("invalid OS hostname was advertised: %q", *presence[0].Hostname)
	}
}
