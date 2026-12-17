package worker

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	server "github.com/nitecon/amux/gateway"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/providers"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/conversation"
)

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
	remote, err := storage.Open(setup, filepath.Join(t.TempDir(), "remote.db"))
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
	local, err := storage.Open(setup, filepath.Join(t.TempDir(), "local.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer local.Close()
	osName := runtime.GOOS
	if osName == "darwin" {
		osName = "macos"
	}
	pool, err := local.CreateWorkerPool(setup, storage.WorkerPool{ID: uuid.NewString(), Server: host.URL, Project: "limit", Directory: t.TempDir(), Provider: "claude", OS: osName, SlotCount: 1})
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
		poolDone <- RunPool(poolCtx, PoolConfig{Store: local, Client: client, PoolID: pool.ID, Open: open, PollInterval: 10 * time.Millisecond, HeartbeatInterval: 20 * time.Millisecond})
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
	waitFor("presence", func() (bool, error) { p, e := remote.Presence(ctx, pool.Project); return len(p) == 1, e })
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
