package worker

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/auth"
	"github.com/nitecon/amux/conversation"
	"github.com/nitecon/amux/providers"
	"github.com/nitecon/amux/storage"
)

type contextPromptSession struct {
	waitingPresenceSession
	prompts chan string
	sink    conversation.Sink
}

func (s *contextPromptSession) Prompt(ctx context.Context, text string) (string, error) {
	select {
	case s.prompts <- text:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	err := s.sink(ctx, conversation.Event{Kind: "turn_completed", SessionID: "context-native", Status: "end_turn"})
	return "end_turn", err
}

func TestWorkerPromptContinuesWhenPatternLookupTimesOut(t *testing.T) {
	canceled := make(chan struct{})
	_, local, client, run, _ := lifecycleGatewayFixture(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == "/v1/patterns":
				<-r.Context().Done()
				close(canceled)
			case strings.HasSuffix(r.URL.Path, "/memories/search"):
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"project_ident":"demo","model_identity":"fixture","results":[]}`)
			default:
				next.ServeHTTP(w, r)
			}
		})
	})
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	prompts := make(chan string, 1)
	workerCtx, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan error, 1)
	go func() {
		done <- Run(workerCtx, Config{Store: local, Client: client, RunID: run.ID, Open: func(openCtx context.Context, _ storage.WorkerRun, sink conversation.Sink) (providers.Session, error) {
			if err := sink(openCtx, conversation.Event{Kind: "session_ready", SessionID: "context-native"}); err != nil {
				return nil, err
			}
			return &contextPromptSession{waitingPresenceSession: waitingPresenceSession{done: make(chan struct{})}, prompts: prompts, sink: sink}, nil
		}})
	}()
	if err := client.Enqueue(ctx, run.Project, run.ConversationID, uuid.NewString(), conversation.Command{Kind: "prompt", Text: "checkout"}); err != nil {
		t.Fatal(err)
	}
	select {
	case text := <-prompts:
		if text != "checkout" {
			t.Fatalf("optional context changed user input: %q", text)
		}
	case <-ctx.Done():
		t.Fatal("optional context prevented prompt delivery")
	}
	select {
	case <-canceled:
	case <-ctx.Done():
		t.Fatal("optional request was not canceled")
	}
	stop()
	select {
	case err := <-done:
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("worker did not stop")
	}
}

func TestWorkerPromptContextSurvivesJournalReopen(t *testing.T) {
	remote, local, client, run, thread := lifecycleGatewayFixture(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/memories/search") {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"project_ident":"demo","model_identity":"fixture","results":[]}`)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	setup := t.Context()
	slot := 0
	if _, err := remote.RegisterTarget(auth.WithEnrolledMachine(setup, uuid.NewString()), run.Project,
		storage.TargetRegistration{Origin: run.Owner, Generation: run.Owner.InstanceID, Slot: &slot}, time.Now()); err != nil {
		t.Fatal(err)
	}
	summary := "Keep local changes when switching a checkout."
	pattern, err := remote.InsertPattern(setup, storage.PatternInsert{Title: "checkout", Summary: &summary, Body: summary, State: "active", Version: "latest", Author: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(setup, 30*time.Second)
	defer cancel()
	prompts := make(chan string, 3)
	start := func(store *storage.Store) (context.CancelFunc, <-chan error) {
		workerCtx, stop := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() {
			done <- Run(workerCtx, Config{Store: store, Client: client, RunID: run.ID, Open: func(openCtx context.Context, _ storage.WorkerRun, sink conversation.Sink) (providers.Session, error) {
				if err := sink(openCtx, conversation.Event{Kind: "session_ready", SessionID: "context-native"}); err != nil {
					return nil, err
				}
				return &contextPromptSession{waitingPresenceSession: waitingPresenceSession{done: make(chan struct{})}, prompts: prompts, sink: sink}, nil
			}})
		}()
		return stop, done
	}
	finish := func(stop context.CancelFunc, done <-chan error) {
		stop()
		select {
		case err := <-done:
			if err != nil && !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal("worker did not stop")
		}
	}
	send := func() string {
		id := uuid.NewString()
		if err := client.Enqueue(ctx, run.Project, thread.ID, id, conversation.Command{Kind: "prompt", Text: "checkout"}); err != nil {
			t.Fatal(err)
		}
		var text string
		select {
		case text = <-prompts:
		case <-ctx.Done():
			t.Fatal("provider did not receive prompt")
		}
		waitLifecycle(t, ctx, func() bool {
			commands, err := remote.ConversationCommands(ctx, run.Project, thread.ID, 0, 100)
			if err != nil {
				t.Fatal(err)
			}
			for _, command := range commands {
				if command.ID == id && command.State == "done" {
					return true
				}
			}
			return false
		})
		return text
	}
	stop, done := start(local)
	t.Cleanup(stop)
	if text := send(); !strings.Contains(text, summary) || !strings.Contains(text, pattern.ID) {
		t.Fatalf("first provider prompt lacks pattern context: %q", text)
	}
	if text := send(); text != "checkout" {
		t.Fatalf("same worker repeated context: %q", text)
	}
	finish(stop, done)
	saved, err := local.WorkerRun(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := local.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := storage.Open(ctx, saved.JournalPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reopened.Close() })
	stop, done = start(reopened)
	t.Cleanup(stop)
	if text := send(); text != "checkout" {
		t.Fatalf("resumed worker repeated context: %q", text)
	}
	finish(stop, done)
	events, err := client.ConversationEvents(ctx, run.Project, thread.ID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	users, receipts := 0, 0
	for _, event := range events {
		if event.Event.Kind != "user_message" {
			continue
		}
		users++
		if event.Event.Text != "checkout" {
			t.Fatalf("context replaced original user input: %q", event.Event.Text)
		}
		if strings.Contains(string(event.Event.Data), "amux_prompt_context") {
			receipts++
			if strings.Contains(string(event.Event.Data), summary) || event.Author == nil {
				t.Fatalf("invalid context receipt: %+v", event)
			}
		}
	}
	if users != 3 || receipts != 1 {
		t.Fatalf("user messages=%d context receipts=%d", users, receipts)
	}
}
