package worker

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nitecon/amux/conversation"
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
			claim:   func() bool { return pending.CompareAndSwap(true, false) },
			restore: func() { pending.Store(true) },
			resolve: func(option string) error {
				if option != "accept" {
					t.Errorf("resolved %q", option)
				}
				if attempts.Add(1) == 1 {
					return errors.New("provider rejected resolution")
				}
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
