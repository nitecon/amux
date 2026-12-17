package worker

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nitecon/amux/worker/conversation"
)

func TestReviewPoolFixtureNotificationsRespectCancellation(t *testing.T) {
	t.Run("prompt", func(t *testing.T) {
		prompt := make(chan struct{}, 1)
		prompt <- struct{}{}
		session := &reviewPoolPromptSession{prompt: prompt, reviewPoolSession: &reviewPoolSession{
			sink: func(ctx context.Context, _ conversation.Event) error { return ctx.Err() },
		}}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { _, err := session.Prompt(ctx, "test"); done <- err }()
		cancel()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("prompt error = %v", err)
			}
		case <-time.After(time.Second):
			// Drain the queue so the pre-fix fixture cannot leak a goroutine.
			<-prompt
			<-done
			t.Fatal("prompt blocked on a full notification channel after cancellation")
		}
	})
	t.Run("open", func(t *testing.T) {
		opened := make(chan reviewPoolOpenedRun, 1)
		opened <- reviewPoolOpenedRun{}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- notifyReviewPoolOpened(ctx, opened, reviewPoolOpenedRun{}) }()
		cancel()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("open notification error = %v", err)
			}
		case <-time.After(time.Second):
			<-opened
			<-done
			t.Fatal("open blocked on a full notification channel after cancellation")
		}
	})
}
