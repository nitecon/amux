package worker

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/conversation"
	"github.com/nitecon/amux/providers"
	"github.com/nitecon/amux/storage"
)

func approvalQuestionFixture(t *testing.T, intercept func(http.Handler) http.Handler) (context.Context, *storage.Store, func(pending func() bool) string, func(approvalRequest) bool, string) {
	t.Helper()
	approvalQuestionDelay, approvalAnswerPoll = time.Millisecond, 5*time.Millisecond
	t.Cleanup(func() { approvalQuestionDelay, approvalAnswerPoll = 2*time.Minute, 5*time.Second })
	remote, _, client, run, thread := lifecycleGatewayFixture(t, intercept)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	if _, err := remote.TransitionTask(ctx, "demo", thread.TaskID, "in_progress", &run.Owner); err != nil {
		t.Fatal(err)
	}
	event := conversation.Event{Kind: "permission", RequestID: "r1", Title: "rm -rf build", Options: []conversation.PermissionOption{
		{ID: "accept", Name: "Allow once", Kind: "allow_once"}, {ID: "decline", Name: "Decline", Kind: "reject_once"}}}
	ask := func(pending func() bool) string { return askApproval(ctx, client, run, event, pending) }
	answer := func(request approvalRequest) bool { return answerApproval(ctx, client, run, event, request) }
	return ctx, remote, ask, answer, thread.TaskID
}

func openApprovalQuestion(t *testing.T, ctx context.Context, remote *storage.Store) string {
	t.Helper()
	var id string
	waitLifecycle(t, ctx, func() bool {
		questions, err := remote.OpenTaskQuestions(ctx, "demo")
		if err != nil || len(questions) != 1 {
			return false
		}
		id = questions[0].ID
		return true
	})
	return id
}

func TestAskApprovalRaisesTaskQuestionAndReturnsTheAnsweredOption(t *testing.T) {
	ctx, remote, ask, _, taskID := approvalQuestionFixture(t, nil)
	for answer, want := range map[string]string{"allow once": "accept", "no, never": "decline"} {
		selected := make(chan string, 1)
		go func() { selected <- ask(func() bool { return true }) }()
		questionID := openApprovalQuestion(t, ctx, remote)
		select {
		case option := <-selected:
			t.Fatalf("returned %q before the user answered", option)
		case <-time.After(20 * time.Millisecond):
		}
		if _, err := remote.AnswerTaskQuestion(ctx, "demo", taskID, questionID, answer); err != nil {
			t.Fatal(err)
		}
		if got := <-selected; got != want {
			t.Fatalf("answer %q selected %q, want %q", answer, got, want)
		}
	}
	// A request decided in the conversation before the delay asks nothing.
	if got := ask(func() bool { return false }); got != "" {
		t.Fatalf("settled request selected %q", got)
	}
	if questions, err := remote.OpenTaskQuestions(ctx, "demo"); err != nil || len(questions) != 0 {
		t.Fatalf("settled request left questions: %v, %v", questions, err)
	}
}

func TestAskApprovalWithdrawsItsQuestionWhenTheConversationDecides(t *testing.T) {
	ctx, remote, ask, _, taskID := approvalQuestionFixture(t, nil)
	var decided atomic.Bool
	selected := make(chan string, 1)
	go func() { selected <- ask(func() bool { return !decided.Load() }) }()
	openApprovalQuestion(t, ctx, remote)
	decided.Store(true) // The desktop answered the permission prompt.
	if got := <-selected; got != "" {
		t.Fatalf("decided request selected %q", got)
	}
	if questions, err := remote.OpenTaskQuestions(ctx, "demo"); err != nil || len(questions) != 0 {
		t.Fatalf("obsolete question stayed open: %v, %v", questions, err)
	}
	task, err := remote.Task(ctx, "demo", taskID)
	if err != nil || task.Task.WaitingOnUser {
		t.Fatalf("task still waits on the user: %+v, %v", task, err)
	}
}

func TestAskApprovalRetriesThroughGatewayOutage(t *testing.T) {
	var failures atomic.Int32
	failures.Store(3)
	ctx, remote, ask, _, taskID := approvalQuestionFixture(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/questions") && r.Method == http.MethodPost && failures.Add(-1) >= 0 {
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	selected := make(chan string, 1)
	go func() { selected <- ask(func() bool { return true }) }()
	questionID := openApprovalQuestion(t, ctx, remote)
	if failures.Load() >= 0 {
		t.Fatalf("question was asked before the outage ended: %d", failures.Load())
	}
	if _, err := remote.AnswerTaskQuestion(ctx, "demo", taskID, questionID, "Allow once"); err != nil {
		t.Fatal(err)
	}
	if got := <-selected; got != "accept" {
		t.Fatalf("selected %q after the outage", got)
	}
}

func TestAnswerApprovalKeepsRequestTheProviderRefusesAndAsksAgain(t *testing.T) {
	ctx, remote, _, answer, taskID := approvalQuestionFixture(t, nil)
	var pending atomic.Bool
	pending.Store(true)
	var attempts atomic.Int32
	done := make(chan bool, 1)
	go func() {
		done <- answer(approvalRequest{
			pending: pending.Load,
			claim:   func() bool { return pending.Load() },
			resolve: func(option string) error {
				if option != "accept" {
					t.Errorf("resolved %q", option)
				}
				if attempts.Add(1) == 1 {
					return errors.New("provider rejected resolution")
				}
				pending.Store(false)
				return nil
			},
		})
	}()
	for range 2 {
		questionID := openApprovalQuestion(t, ctx, remote)
		if _, err := remote.AnswerTaskQuestion(ctx, "demo", taskID, questionID, "Allow once"); err != nil {
			t.Fatal(err)
		}
	}
	if !<-done || attempts.Load() != 2 || pending.Load() {
		t.Fatalf("answered attempts=%d pending=%v", attempts.Load(), pending.Load())
	}
}

// refusingSession leaves its permission request pending when the first
// decision is refused, as a provider does for an option it did not offer.
type refusingSession struct {
	done     chan struct{}
	sink     conversation.Sink
	refusals atomic.Int32
	resolved chan string
}

func (s *refusingSession) Prompt(ctx context.Context, _ string) (string, error) {
	if err := s.sink(ctx, conversation.Event{Kind: "permission", SessionID: "native", RequestID: "r1", Title: "rm -rf build", Options: []conversation.PermissionOption{
		{ID: "accept", Name: "Allow once", Kind: "allow_once"}, {ID: "decline", Name: "Decline", Kind: "reject_once"}}}); err != nil {
		return "", err
	}
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-s.done:
		return "", errors.New("closed")
	case option := <-s.resolved:
		return option, s.sink(ctx, conversation.Event{Kind: "turn_completed", SessionID: "native", Status: "end_turn"})
	}
}
func (s *refusingSession) ResolvePermission(_ context.Context, _, option string) error {
	if s.refusals.Add(-1) >= 0 {
		return errors.New("provider refused the decision")
	}
	s.resolved <- option
	return nil
}
func (s *refusingSession) Done() <-chan struct{} { return s.done }
func (s *refusingSession) Err() error            { return nil }
func (s *refusingSession) Close() error          { return nil }

func TestRunKeepsRequestAndQuestionWhenTheProviderRefusesAConversationDecision(t *testing.T) {
	for _, later := range []string{"conversation", "task"} {
		t.Run(later, func(t *testing.T) {
			approvalQuestionDelay, approvalAnswerPoll = time.Millisecond, 5*time.Millisecond
			t.Cleanup(func() { approvalQuestionDelay, approvalAnswerPoll = 2*time.Minute, 5*time.Second })
			remote, local, client, run, thread := lifecycleGatewayFixture(t, nil)
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			if _, err := remote.TransitionTask(ctx, "demo", thread.TaskID, "in_progress", &run.Owner); err != nil {
				t.Fatal(err)
			}
			provider := &refusingSession{done: make(chan struct{}), resolved: make(chan string, 1)}
			provider.refusals.Store(1)
			workerCtx, stop := context.WithCancel(ctx)
			done := make(chan error, 1)
			go func() {
				done <- Run(workerCtx, Config{Store: local, Client: client, RunID: run.ID, Open: func(ctx context.Context, _ storage.WorkerRun, sink conversation.Sink) (providers.Session, error) {
					provider.sink = sink
					return provider, sink(ctx, conversation.Event{Kind: "session_ready", SessionID: "native"})
				}})
			}()
			defer func() { stop(); <-done }()
			if err := client.Enqueue(ctx, "demo", thread.ID, uuid.NewString(), conversation.Command{Kind: "prompt", Text: "Clean up"}); err != nil {
				t.Fatal(err)
			}
			questionID := openApprovalQuestion(t, ctx, remote)
			// latestPermission waits for the request to be published after an event.
			latestPermission := func(after string) string {
				t.Helper()
				var permission string
				waitLifecycle(t, ctx, func() bool {
					events, err := remote.ConversationEvents(ctx, "demo", thread.ID, 0, 100)
					if err != nil {
						t.Fatal(err)
					}
					for _, event := range events {
						if event.Event.Kind == "permission" {
							permission = event.ID
						}
					}
					return permission != "" && permission != after
				})
				return permission
			}
			permission := latestPermission("")
			decide := func(want string) {
				t.Helper()
				id := uuid.NewString()
				if err := client.Enqueue(ctx, "demo", thread.ID, id, conversation.Command{Kind: "permission", PermissionEventID: permission, OptionID: "accept"}); err != nil {
					t.Fatal(err)
				}
				waitLifecycle(t, ctx, func() bool {
					commands, err := remote.ConversationCommands(ctx, "demo", thread.ID, 0, 100)
					if err != nil {
						t.Fatal(err)
					}
					for _, command := range commands {
						if command.ID == id && (command.State == "done" || command.State == "rejected") {
							if command.State != want {
								t.Fatalf("decision ended %s, want %s", command.State, want)
							}
							return true
						}
					}
					return false
				})
			}
			decide("rejected")
			// The refused request is published again so the conversation can decide it.
			permission = latestPermission(permission)
			// The refused request is still pending, so its question stays open.
			time.Sleep(20 * approvalAnswerPoll)
			if questions, err := remote.OpenTaskQuestions(ctx, "demo"); err != nil || len(questions) != 1 || questions[0].ID != questionID {
				t.Fatalf("question after the refused decision: %+v, %v", questions, err)
			}
			if later == "conversation" {
				decide("done")
			} else if _, err := remote.AnswerTaskQuestion(ctx, "demo", thread.TaskID, questionID, "Allow once"); err != nil {
				t.Fatal(err)
			}
			waitLifecycle(t, ctx, func() bool {
				questions, err := remote.OpenTaskQuestions(ctx, "demo")
				if err != nil {
					t.Fatal(err)
				}
				events, err := remote.ConversationEvents(ctx, "demo", thread.ID, 0, 100)
				if err != nil {
					t.Fatal(err)
				}
				completed := false
				for _, event := range events {
					completed = completed || event.Event.Kind == "turn_completed"
				}
				return len(questions) == 0 && completed
			})
			if provider.refusals.Load() != -1 {
				t.Fatalf("provider saw %d decisions, want 2", 1-provider.refusals.Load())
			}
		})
	}
}

func TestAskApprovalReusesTheQuestionWhenTheResponseToACommittedAskIsLost(t *testing.T) {
	var lost atomic.Int32
	lost.Store(2)
	ctx, remote, ask, _, taskID := approvalQuestionFixture(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/questions") && r.Method == http.MethodPost && lost.Add(-1) >= 0 {
				// The gateway commits the question, and the caller sees an outage.
				next.ServeHTTP(httptest.NewRecorder(), r)
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	var pending atomic.Bool
	pending.Store(true)
	selected := make(chan string, 1)
	go func() { selected <- ask(pending.Load) }()
	waitLifecycle(t, ctx, func() bool { return lost.Load() < 0 })
	openApprovalQuestion(t, ctx, remote)
	pending.Store(false)
	if got := <-selected; got != "" {
		t.Fatalf("selected %q for a request settled elsewhere", got)
	}
	questions, err := remote.OpenTaskQuestions(ctx, "demo")
	if err != nil || len(questions) != 0 {
		t.Fatalf("open questions after settlement: %+v, %v", questions, err)
	}
	detail, err := remote.Task(ctx, "demo", taskID)
	if err != nil {
		t.Fatal(err)
	}
	asked := 0
	for _, comment := range detail.Comments {
		if strings.HasPrefix(comment.Content, "Question for the user:") {
			asked++
		}
	}
	if asked != 1 || detail.Task.WaitingOnUser {
		t.Fatalf("questions asked %d, waiting on user %v", asked, detail.Task.WaitingOnUser)
	}
}
