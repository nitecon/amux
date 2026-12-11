package worker

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/nitecon/amux/conversation"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
)

// approvalQuestionDelay is how long a permission request may wait for a
// decision in the conversation before the worker asks on the task, and
// approvalAnswerPoll is how often it then checks for the answer.
var (
	approvalQuestionDelay = 2 * time.Minute
	approvalAnswerPoll    = 5 * time.Second
)

// askApproval raises a permission request nobody decided as a task question,
// so an unattended task shows that it waits on the user. It returns the option
// the user's answer selects: the named option, or the request's rejection for
// any other answer. It returns "" when the conversation has no task, the
// gateway refuses the question, ctx ends, or the request was settled elsewhere
// (pending reports false); in the last case it withdraws its question.
// Gateway outages are retried for as long as the request is pending.
func askApproval(ctx context.Context, client *gatewayclient.Client, run storage.WorkerRun, event conversation.Event, pending func() bool) string {
	if !waitContext(ctx, approvalQuestionDelay) || !pending() {
		return ""
	}
	// retry repeats a gateway call through outages and reports whether it
	// succeeded while the request was still pending.
	retry := func(call func() error) bool {
		for {
			err := call()
			if err == nil {
				return pending()
			}
			if !gatewayclient.Retryable(err) || !waitContext(ctx, approvalAnswerPoll) || !pending() {
				return false
			}
		}
	}
	var thread *storage.Conversation
	if !retry(func() (err error) { thread, err = client.Conversation(ctx, run.Project, run.ConversationID); return }) || thread.TaskID == "" {
		return ""
	}
	title := strings.TrimSpace(event.Title)
	if len(title) > 2000 {
		title = title[:2000] + "…"
	}
	names := make([]string, 0, len(event.Options))
	for _, option := range event.Options {
		names = append(names, option.Name)
	}
	// The request reference makes the text unique to this request: the gateway
	// returns the open question again when a retry repeats a committed ask.
	text := "I need approval to continue: " + title + "\n\nAnswer with one of the options, or decide it in this task's conversation. Any other answer denies the request.\n\nRequest: " + event.RequestID
	var question storage.TaskQuestion
	asked := retry(func() error {
		raw, err := client.AskTaskQuestion(ctx, run.Project, thread.TaskID, text, names, &run.Owner)
		if err != nil {
			return err
		}
		return json.Unmarshal(raw, &question)
	})
	if question.ID == "" {
		return ""
	}
	prefix := storage.TaskAnswerComment(question.Question, "")
	for asked && waitContext(ctx, approvalAnswerPoll) && pending() {
		detail, err := client.TaskDetail(ctx, run.Project, thread.TaskID)
		if err != nil {
			continue
		}
		for _, comment := range detail.Comments {
			answer, ok := strings.CutPrefix(comment.Content, prefix)
			if !ok || comment.AuthorType != "user" || comment.CreatedAt < question.CreatedAt {
				continue
			}
			reject := ""
			for _, option := range event.Options {
				if strings.EqualFold(strings.TrimSpace(answer), strings.TrimSpace(option.Name)) {
					return option.ID
				}
				if reject == "" && option.Kind == "reject_once" {
					reject = option.ID
				}
			}
			return reject
		}
	}
	// The request was decided in the conversation or the worker is stopping,
	// so nobody will act on an answer.
	withdraw, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	for {
		if err := client.WithdrawTaskQuestion(withdraw, run.Project, thread.TaskID, question.ID, &run.Owner); !gatewayclient.Retryable(err) || !waitContext(withdraw, approvalAnswerPoll) {
			return ""
		}
	}
}

// approvalRequest is one pending permission request as the worker tracks it.
type approvalRequest struct {
	pending func() bool        // The request still waits for a decision the provider accepts.
	claim   func() bool        // Take the turn to decide it; false while another decision is in flight.
	resolve func(string) error // Send the selected option to the provider and give the turn back.
}

// answerApproval asks on the task until the provider accepts an answer and
// reports whether it did. A request the provider refuses stays pending and is
// asked again, so a provider error never loses it. An answer that arrives
// while a conversation decision is in flight waits for that decision.
func answerApproval(ctx context.Context, client *gatewayclient.Client, run storage.WorkerRun, event conversation.Event, request approvalRequest) bool {
	for {
		option := askApproval(ctx, client, run, event, request.pending)
		if option == "" {
			return false
		}
		for !request.claim() {
			if !request.pending() || !waitContext(ctx, approvalAnswerPoll) {
				return false
			}
		}
		if request.resolve(option) == nil {
			return true
		}
	}
}

func waitContext(ctx context.Context, duration time.Duration) bool {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}
