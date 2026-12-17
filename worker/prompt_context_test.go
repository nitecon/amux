package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/auth"
	"github.com/nitecon/amux/providers"
	"github.com/nitecon/amux/providers/codex"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/tools"
	"github.com/nitecon/amux/worker/conversation"
	"github.com/nitecon/amux/worktrees"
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

func TestWorkerPromptContextUsesTaskWorktree(t *testing.T) {
	testWorkerPromptContextUsesTaskWorktree(t, false)
}

func TestMissingThreadRecoveryUsesTaskWorktree(t *testing.T) {
	testWorkerPromptContextUsesTaskWorktree(t, true)
}

func testWorkerPromptContextUsesTaskWorktree(t *testing.T, recoverMissing bool) {
	setup := t.Context()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	remote, local, client, host, pool, slot := poolRegistrationFixture(t, setup, "github.com/example/native-pool", true, http.DefaultTransport)
	defer remote.Close()
	defer local.Close()
	defer host.Close()
	defer host.Config.Handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	origin := t.TempDir()
	runGit(t, origin, "init", "--bare", "--initial-branch=main")
	runGit(t, pool.Directory, "symbolic-ref", "HEAD", "refs/heads/main")
	ssh := filepath.Join(home, "fixture-ssh")
	quote := func(path string) string {
		return "'" + strings.ReplaceAll(filepath.ToSlash(path), "'", "'\"'\"'") + "'"
	}
	script := fmt.Sprintf("#!/bin/sh\nfor arg do command=$arg; done\ncase \"$command\" in\n  git-upload-pack*) exec git-upload-pack %s ;;\n  git-receive-pack*) exec git-receive-pack %s ;;\n  *) exit 1 ;;\nesac\n", quote(origin), quote(origin))
	if err := os.WriteFile(ssh, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	runGit(t, pool.Directory, "config", "core.sshCommand", quote(ssh))
	if err := os.WriteFile(filepath.Join(pool.Directory, "fixture.txt"), []byte("fixture\n"), 0600); err != nil {
		t.Fatal(err)
	}
	runGit(t, pool.Directory, "add", "fixture.txt")
	runGit(t, pool.Directory, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-m", "initial commit")
	runGit(t, pool.Directory, "push", "origin", "main")
	task, err := remote.InsertTask(setup, storage.TaskInsert{Project: pool.Project, Title: "task context", Reporter: "test"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = remote.TransitionTask(setup, pool.Project, task.ID, "in_progress", &slot.Owner); err != nil {
		t.Fatal(err)
	}
	thread, err := remote.CreateConversation(setup, pool.Project, task.ID, &slot.Owner)
	if err != nil {
		t.Fatal(err)
	}
	run := storage.WorkerRun{ID: uuid.NewString(), Server: host.URL, Project: pool.Project, ConversationID: thread.ID, Directory: pool.Directory, Owner: slot.Owner}
	if err := local.SaveWorkerRun(setup, run); err != nil {
		t.Fatal(err)
	}
	if recoverMissing {
		if _, err := local.QueueWorkerEvent(setup, run.ID, conversation.Event{Kind: "session_ready", SessionID: "old-native"}); err != nil {
			t.Fatal(err)
		}
		if err := Flush(setup, local, client, run.ID); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(setup, 30*time.Second)
	defer cancel()
	workerCtx, stop := context.WithCancel(ctx)
	defer stop()
	prompts := make(chan string, 1)
	done := make(chan error, 1)
	const marker = "TASK_WORKTREE_CONTEXT_MARKER"
	go func() {
		done <- Run(workerCtx, Config{Store: local, Client: client, RunID: run.ID, Open: func(openCtx context.Context, actual storage.WorkerRun, sink conversation.Sink) (providers.Session, error) {
			if actual.Directory == pool.Directory || !worktrees.New(actual.Directory).IsManagedWorktree(openCtx) {
				return nil, fmt.Errorf("provider did not open task worktree: %s", actual.Directory)
			}
			if recoverMissing && actual.NativeSessionID == "old-native" {
				return nil, codex.ErrMissingThread
			}
			dir := filepath.Join(actual.Directory, ".agents", "knowledge")
			if err := os.MkdirAll(dir, 0700); err != nil {
				return nil, err
			}
			doc := "---\nokf_version: \"0.2\"\ntype: Guide\ntitle: Checkout integrity\nstatus: stable\n---\n# Checkout integrity\n\nCheckout integrity token: " + marker + "\n"
			if err := os.WriteFile(filepath.Join(dir, "guide.md"), []byte(doc), 0600); err != nil {
				return nil, err
			}
			if _, err := tools.Index(openCtx, client, pool.Project, actual.Directory); err != nil {
				return nil, err
			}
			if err := sink(openCtx, conversation.Event{Kind: "session_ready", SessionID: "context-native"}); err != nil {
				return nil, err
			}
			return &contextPromptSession{waitingPresenceSession: waitingPresenceSession{done: make(chan struct{})}, prompts: prompts, sink: sink}, nil
		}})
	}()
	command := uuid.NewString()
	if err := client.Enqueue(ctx, pool.Project, thread.ID, command, conversation.Command{Kind: "prompt", Text: "checkout integrity"}); err != nil {
		t.Fatal(err)
	}
	select {
	case text := <-prompts:
		if !strings.Contains(text, marker) {
			t.Fatalf("task worktree context missing from prompt: %q", text)
		}
	case err := <-done:
		t.Fatalf("worker stopped before prompt: %v", err)
	case <-ctx.Done():
		t.Fatal("provider did not receive prompt")
	}
	saved, err := local.WorkerRun(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved == nil || saved.Directory != pool.Directory {
		t.Fatalf("saved recovery run = %+v, want directory %q", saved, pool.Directory)
	}
	waitLifecycle(t, ctx, func() bool {
		events, err := client.ConversationEvents(ctx, pool.Project, thread.ID, 0, 100)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range events {
			if e.Event.Kind != "user_message" || e.Event.MessageID != command {
				continue
			}
			var data struct {
				Receipt struct {
					Knowledge []string `json:"knowledge"`
				} `json:"amux_prompt_context"`
			}
			if err := json.Unmarshal(e.Event.Data, &data); err != nil {
				t.Fatal(err)
			}
			want := "okf://github.com/example/native-pool.git/.agents/knowledge/guide.md"
			if len(data.Receipt.Knowledge) != 1 || data.Receipt.Knowledge[0] != want {
				t.Fatalf("knowledge receipt = %v, want %s once", data.Receipt.Knowledge, want)
			}
			return true
		}
		return false
	})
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

func TestWorkerPromptRecordsFailedMemoryRecall(t *testing.T) {
	_, local, client, run, thread := lifecycleGatewayFixture(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/memories/search") {
				http.Error(w, `{"error":"inference unavailable"}`, http.StatusServiceUnavailable)
				return
			}
			next.ServeHTTP(w, r)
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
			t.Fatalf("failed recall changed user input: %q", text)
		}
	case <-ctx.Done():
		t.Fatal("failed recall prevented prompt delivery")
	}
	waitLifecycle(t, ctx, func() bool {
		events, err := client.ConversationEvents(ctx, run.Project, thread.ID, 0, 100)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range events {
			if e.Event.Kind == "state" && e.Event.Status == "memory_recall_failed" {
				if !strings.HasPrefix(e.Event.Text, "This turn ran without memory: memory recall failed") {
					t.Fatalf("recall failure text = %q", e.Event.Text)
				}
				return true
			}
		}
		return false
	})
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
