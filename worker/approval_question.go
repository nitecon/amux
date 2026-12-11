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
// request was settled elsewhere (pending reports false), or ctx ends.
func askApproval(ctx context.Context, client *gatewayclient.Client, run storage.WorkerRun, event conversation.Event, pending func() bool) string {
	if !waitContext(ctx, approvalQuestionDelay) || !pending() {
		return ""
	}
	thread, err := client.Conversation(ctx, run.Project, run.ConversationID)
	if err != nil || thread.TaskID == "" {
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
	raw, err := client.AskTaskQuestion(ctx, run.Project, thread.TaskID,
		"I need approval to continue: "+title+"\n\nAnswer with one of the options, or decide it in this task's conversation. Any other answer denies the request.", names, &run.Owner)
	var question storage.TaskQuestion
	if err != nil || json.Unmarshal(raw, &question) != nil || question.Question == "" {
		return ""
	}
	prefix := storage.TaskAnswerComment(question.Question, "")
	for waitContext(ctx, approvalAnswerPoll) && pending() {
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
	return ""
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
