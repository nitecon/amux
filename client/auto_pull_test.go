package client

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func TestWatchAutoPullScheduleAndToggle(t *testing.T) {
	tests := []struct {
		name      string
		enabled   bool
		reenable  bool
		wantCalls int
	}{
		{name: "runs on startup and interval when enabled", enabled: true, wantCalls: 2},
		{name: "skips while disabled and runs when re-enabled", enabled: false, reenable: true, wantCalls: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var on atomic.Bool
			on.Store(tt.enabled)
			calls := make(chan struct{}, 16)
			interval := 20 * time.Millisecond
			if tt.reenable {
				interval = time.Hour
			}
			runner := watchAutoPull(t.Context(), interval, on.Load, func(passCtx context.Context) error {
				if _, hasDeadline := passCtx.Deadline(); hasDeadline {
					t.Errorf("pass context unexpectedly set a whole-sweep deadline")
				}
				calls <- struct{}{}
				return nil
			})
			defer runner.stop()

			if tt.reenable {
				select {
				case <-calls:
					t.Fatal("auto-pull ran while disabled")
				case <-time.After(30 * time.Millisecond):
				}
				on.Store(true)
				runner.setEnabled(t.Context(), true)
			}

			deadline := time.After(2 * time.Second)
			for i := 0; i < tt.wantCalls; i++ {
				select {
				case <-calls:
				case <-deadline:
					t.Fatalf("watchAutoPull calls\n Recv: %d\n Want at least %d", i, tt.wantCalls)
				}
			}
		})
	}
}

func TestDisablingAutoPullCancelsActivePassBeforeReturning(t *testing.T) {
	started := make(chan struct{})
	var passExited atomic.Bool
	var on atomic.Bool
	on.Store(true)
	runner := watchAutoPull(t.Context(), time.Hour, on.Load, func(ctx context.Context) error {
		close(started)
		<-ctx.Done()
		time.Sleep(25 * time.Millisecond)
		passExited.Store(true)
		return ctx.Err()
	})
	defer runner.stop()
	<-started
	on.Store(false)
	runner.setEnabled(t.Context(), false)
	if !passExited.Load() {
		t.Fatal("setEnabled(false) returned before active auto-pull pass finished canceling")
	}
}

func TestStoppingAutoPullCancelsActivePass(t *testing.T) {
	started := make(chan struct{})
	runner := watchAutoPull(context.Background(), time.Hour, func() bool { return true }, func(ctx context.Context) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	})
	<-started
	done := make(chan struct{})
	go func() { runner.stop(); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("stop did not cancel active auto-pull pass")
	}
}
