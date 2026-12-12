package amuxruntime

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/nitecon/amux/eventbus"
	"github.com/nitecon/amux/gateway"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
)

func TestWorktreeReconciliationBroadcastsToIdleClients(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	handler, err := gateway.NewHandler(store, "key")
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(handler)
	defer host.Close()
	var clients []chan struct{}
	for range 2 {
		client, err := gatewayclient.New(host.URL, "key", nil)
		if err != nil {
			t.Fatal(err)
		}
		calls := make(chan struct{}, 16)
		stop := watchWorktreeReconciliation(ctx, client, func(context.Context) error {
			calls <- struct{}{}
			return nil
		})
		defer stop()
		// Startup and stream-ready reconciliation require no agents or pool slots.
		for range 2 {
			select {
			case <-calls:
			case <-ctx.Done():
				t.Fatal("missing startup/connection reconciliation")
			}
		}
		clients = append(clients, calls)
	}
	store.EventBus().Publish(eventbus.Event{Topic: eventbus.TaskChanged})
	for _, calls := range clients {
		select {
		case <-calls:
		case <-ctx.Done():
			t.Fatal("task broadcast did not reconcile every idle client")
		}
	}
}

func TestWorktreeReconciliationResynchronizesAfterReconnect(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	disconnect := make(chan struct{}, 1)
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		if err := wsjson.Write(ctx, conn, map[string]any{"version": 1, "type": "ready"}); err != nil {
			return
		}
		select {
		case <-disconnect:
			_ = conn.Close(websocket.StatusGoingAway, "offline")
		case <-conn.CloseRead(ctx).Done():
		}
	}))
	defer host.Close()
	client, _ := gatewayclient.New(host.URL, "key", nil)
	calls := make(chan struct{}, 8)
	stop := watchWorktreeReconciliation(ctx, client, func(context.Context) error {
		calls <- struct{}{}
		return nil
	})
	defer stop()
	for range 2 {
		select {
		case <-calls:
		case <-ctx.Done():
			t.Fatal("missing initial reconciliation")
		}
	}
	disconnect <- struct{}{}
	select {
	case <-calls:
	case <-ctx.Done():
		t.Fatal("reconnected client did not reconcile changes missed while offline")
	}
}

func TestStoppingWorktreeReconciliationCancelsActivePass(t *testing.T) {
	client, err := gatewayclient.New("http://127.0.0.1:1", "key", nil)
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	stop := watchWorktreeReconciliation(context.Background(), client, func(ctx context.Context) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	})
	<-started
	done := make(chan struct{})
	go func() { stop(); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("stop did not cancel active cleanup and stream retry")
	}
}

func TestFailedWorktreeReconciliationBacksOffInsteadOfRetryingOnWake(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	previous := reconcileBackoff
	reconcileBackoff = func(int) time.Duration { return time.Hour }
	defer func() { reconcileBackoff = previous }()
	// Each connection sends ready and drops, so the client wakes reconciliation
	// about once a second, like a busy gateway invalidating navigation.
	var connections atomic.Int32
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		connections.Add(1)
		_ = wsjson.Write(ctx, conn, map[string]any{"version": 1, "type": "ready"})
		_ = conn.Close(websocket.StatusGoingAway, "offline")
	}))
	defer host.Close()
	client, _ := gatewayclient.New(host.URL, "key", nil)
	var calls atomic.Int32
	stop := watchWorktreeReconciliation(ctx, client, func(context.Context) error {
		calls.Add(1)
		return errors.New("worktree /w/a: git status: context deadline exceeded")
	})
	defer stop()
	for connections.Load() < 3 && ctx.Err() == nil {
		time.Sleep(50 * time.Millisecond)
	}
	if ctx.Err() != nil {
		t.Fatal("fixture did not deliver repeated wakes")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("failed reconciliation ran %d times during backoff, want 1", got)
	}
}
