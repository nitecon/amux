package worker

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nitecon/amux/conversation"
)

func TestAskApprovalRaisesTaskQuestionAndReturnsTheAnsweredOption(t *testing.T) {
	approvalQuestionDelay, approvalAnswerPoll = time.Millisecond, 5*time.Millisecond
	t.Cleanup(func() { approvalQuestionDelay, approvalAnswerPoll = 2*time.Minute, 5*time.Second })
	remote, _, client, run, thread := lifecycleGatewayFixture(t, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if _, err := remote.TransitionTask(ctx, "demo", thread.TaskID, "in_progress", &run.Owner); err != nil {
		t.Fatal(err)
	}
	event := conversation.Event{Kind: "permission", RequestID: "r1", Title: "rm -rf build", Options: []conversation.PermissionOption{
		{ID: "accept", Name: "Allow once", Kind: "allow_once"}, {ID: "decline", Name: "Decline", Kind: "reject_once"}}}
	pending := func() bool { return true }
	for answer, want := range map[string]string{"allow once": "accept", "no, never": "decline"} {
		selected := make(chan string, 1)
		go func() { selected <- askApproval(ctx, client, run, event, pending) }()
		var questionID string
		waitLifecycle(t, ctx, func() bool {
			questions, err := remote.OpenTaskQuestions(ctx, "demo")
			if err != nil || len(questions) != 1 {
				return false
			}
			questionID = questions[0].ID
			return true
		})
		select {
		case option := <-selected:
			t.Fatalf("returned %q before the user answered", option)
		case <-time.After(20 * time.Millisecond):
		}
		if _, err := remote.AnswerTaskQuestion(ctx, "demo", thread.TaskID, questionID, answer); err != nil {
			t.Fatal(err)
		}
		if got := <-selected; got != want {
			t.Fatalf("answer %q selected %q, want %q", answer, got, want)
		}
	}
	// A request decided in the conversation before the delay asks nothing.
	var settled atomic.Bool
	settled.Store(true)
	if got := askApproval(ctx, client, run, event, func() bool { return !settled.Load() }); got != "" {
		t.Fatalf("settled request selected %q", got)
	}
	if questions, err := remote.OpenTaskQuestions(ctx, "demo"); err != nil || len(questions) != 0 {
		t.Fatalf("settled request left questions: %v, %v", questions, err)
	}
}
