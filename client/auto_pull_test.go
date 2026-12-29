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
		wake      bool
		wantCalls int
	}{
		{name: "runs on startup and interval when enabled", enabled: true, wantCalls: 2},
		{name: "skips while disabled and runs when re-enabled via wake", enabled: false, wake: true, wantCalls: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var on atomic.Bool
			on.Store(tt.enabled)
			wake := make(chan struct{}, 1)
			calls := make(chan struct{}, 16)
			interval := 20 * time.Millisecond
			if tt.wake {
				interval = time.Hour
			}
			stop := watchAutoPull(t.Context(), interval, on.Load, func(context.Context) error {
				calls <- struct{}{}
				return nil
			}, wake)
			defer stop()

			if tt.wake {
				select {
				case <-calls:
					t.Fatal("auto-pull ran while disabled")
				case <-time.After(30 * time.Millisecond):
				}
				on.Store(true)
				wake <- struct{}{}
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

func TestStoppingAutoPullCancelsActivePass(t *testing.T) {
	started := make(chan struct{})
	stop := watchAutoPull(context.Background(), time.Hour, func() bool { return true }, func(ctx context.Context) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}, nil)
	<-started
	done := make(chan struct{})
	go func() { stop(); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("stop did not cancel active auto-pull pass")
	}
}
