package worker

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestPoolFixturePromptCancelsWhenStartNotificationIsFull(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	session := &poolFixtureSession{started: make(chan string, 1), done: make(chan struct{}), release: make(chan struct{})}
	session.started <- "already queued"
	result := make(chan error, 1)
	go func() { _, err := session.Prompt(ctx, "new prompt"); result <- err }()
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("prompt returned %v", err)
		}
	case <-time.After(time.Second):
		<-session.started
		<-result
		t.Fatal("prompt blocked on its full notification channel after cancellation")
	}
}
