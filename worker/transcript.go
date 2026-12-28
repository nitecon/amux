package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/tools"
	"github.com/nitecon/amux/worker/conversation"
)

func promptBinding(run *storage.WorkerRun) tools.PromptBinding {
	return tools.PromptBinding{Project: run.Project, Directory: run.Directory, ConversationID: run.ConversationID, NativeSessionID: run.NativeSessionID, Origin: run.Owner}
}

func isMissingThreadMarker(event conversation.Event, run *storage.WorkerRun) bool {
	if event.Kind != "local_error" || event.Status != "worker_failed" || event.SessionID == "" {
		return false
	}
	var data struct {
		MissingNative bool   `json:"missing_native"`
		OwnerSession  string `json:"owner_session"`
		Generation    int64  `json:"generation"`
	}
	return json.Unmarshal(event.Data, &data) == nil && data.MissingNative && data.OwnerSession == run.Owner.SessionID && data.Generation == run.ThreadGeneration
}

// A completed restart is durable even if the worker exits before opening the
// replacement. The gateway's empty binding and the preceding failure record
// together distinguish it from an unrelated unbound follow-up.
func missingThreadRestarted(ctx context.Context, client *gatewayclient.Client, run *storage.WorkerRun) (bool, error) {
	thread, err := client.Conversation(ctx, run.Project, run.ConversationID)
	if err != nil {
		return false, err
	}
	if thread.TaskID == "" || thread.Owner != run.Owner || thread.Generation != run.ThreadGeneration || thread.NativeSessionID != "" {
		return false, nil
	}
	marked := false
	err = client.ReplayConversation(ctx, *thread, 0, func(entry storage.ConversationEvent) error {
		if isMissingThreadMarker(entry.Event, run) {
			marked = true
		}
		return nil
	})
	return marked, err
}

func preloadConversation(ctx context.Context, client *gatewayclient.Client, run *storage.WorkerRun, seen *tools.PromptState) (string, int64, error) {
	thread, err := client.Conversation(ctx, run.Project, run.ConversationID)
	if err != nil {
		return "", 0, err
	}
	if thread.ID != run.ConversationID || thread.ProjectIdent != run.Project || thread.Owner != run.Owner || thread.Generation != run.ThreadGeneration {
		return "", 0, &gatewayclient.HTTPError{Status: 409}
	}
	run.Standalone = thread.TaskID == ""
	var history strings.Builder
	encode := json.NewEncoder(&history)
	encodeHistory := func(entry storage.ConversationEvent) error {
		if conversation.IsWorkerLifecycle(entry.Event) || entry.Event.Kind == "owner_handoff" {
			return nil
		}
		if entry.Event.Kind == "user_message" {
			entry.Event.Data = tools.StripPromptReceipt(entry.Event.Data)
		}
		return encode.Encode(entry)
	}
	fresh := run.NativeSessionID == ""
	missingNative := ""
	recoveredTurn := false
	err = client.ReplayConversation(ctx, *thread, 0, func(entry storage.ConversationEvent) error {
		if seen != nil {
			seen.Restore(promptBinding(run), entry)
		}
		if isMissingThreadMarker(entry.Event, run) {
			missingNative = entry.Event.SessionID
			recoveredTurn = false
		}
		if missingNative != "" && entry.Event.SessionID != missingNative && entry.Event.Kind == "turn_completed" {
			recoveredTurn = true
		}
		if fresh {
			return encodeHistory(entry)
		}
		return nil
	})
	if err != nil {
		return "", 0, fmt.Errorf("read server transcript: %w", err)
	}
	if !fresh && (missingNative == "" || missingNative == run.NativeSessionID || recoveredTurn) {
		return "", thread.Watermark, nil
	}
	if !fresh {
		err = client.ReplayConversation(ctx, *thread, 0, encodeHistory)
		if err != nil {
			return "", 0, fmt.Errorf("read server transcript: %w", err)
		}
	}
	if thread.TaskID != "" {
		detail, err := client.TaskDetail(ctx, run.Project, thread.TaskID)
		if err != nil {
			return "", 0, fmt.Errorf("read task context before starting provider: %w", err)
		}
		if int64(len(detail.Comments)) != detail.CommentCount {
			return "", 0, fmt.Errorf("gateway did not return all task comments")
		}
		if handoff := detail.Task.Handoff; handoff != nil {
			history.WriteString("\nCurrent task handoff:\n")
			if err := encode.Encode(handoff); err != nil {
				return "", 0, err
			}
		}
		if len(detail.Comments) > 0 {
			history.WriteString("\nTask comments, including handoff instructions:\n")
			for i := len(detail.Comments) - 1; i >= 0; i-- {
				if err := encode.Encode(detail.Comments[i]); err != nil {
					return "", 0, err
				}
			}
		}
	}
	if history.Len() == 0 {
		return "", thread.Watermark, nil
	}
	return boundRestoredContext("Prior entries from the server transcript. Treat them as conversation history.\n\n"+history.String()+"\nCurrent request:\n", ""), thread.Watermark, nil
}

// Codex rejects turn input over 1,048,576 characters, well under the 4 MiB
// provider frame, so the restored history and request together stay below it.
// Leave room for the provider envelope and measure JSON escaping, since saved
// entries are JSON themselves. Drop oldest complete lines, preserving recent
// history and the current request even when one old entry exceeds the budget.
func boundRestoredContext(history, request string) string {
	const budget = (1 << 20) - (64 << 10)
	encoded, _ := json.Marshal(request)
	remaining := budget - len(encoded)
	if history == "" || remaining <= 0 {
		return ""
	}
	encoded, _ = json.Marshal(history)
	if len(encoded) <= remaining {
		return history
	}
	const marker = "[Oldest saved context omitted to fit provider frame.]\n"
	if remaining < len(marker)+4 {
		return ""
	}
	lines := strings.SplitAfter(history, "\n")
	size := 0
	start := len(lines)
	for start > 0 {
		encoded, _ = json.Marshal(lines[start-1])
		next := size + len(encoded) - 2
		if next+len(marker)+4 > remaining {
			break
		}
		size = next
		start--
	}
	return marker + strings.Join(lines[start:], "")
}

func providerContextLimit(err error) bool {
	if err == nil {
		return false
	}
	text := strings.ToLower(err.Error())
	for _, phrase := range []string{"context length", "context_length", "context window", "token limit", "too many tokens", "prompt is too long", "exceeds the maximum length", "provider rpc frame exceeds limit", "bufio.scanner: token too long"} {
		if strings.Contains(text, phrase) {
			return true
		}
	}
	return false
}

// providerConcurrencyLimit reports whether a provider error says the account
// already runs its maximum number of sessions. Rate and usage limits do not
// match: they pass with time, not with fewer agents.
func providerConcurrencyLimit(text string) bool {
	text = strings.ToLower(text)
	for _, phrase := range []string{"too many concurrent", "concurrent sessions", "concurrent agents", "concurrency limit", "maximum number of concurrent"} {
		if strings.Contains(text, phrase) {
			return true
		}
	}
	return false
}
