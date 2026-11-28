package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/nitecon/amux/gatewayclient"
	"github.com/nitecon/amux/storage"
)

func preloadConversation(ctx context.Context, client *gatewayclient.Client, run storage.WorkerRun) (string, int64, error) {
	thread, err := client.Conversation(ctx, run.Project, run.ConversationID)
	if err != nil {
		return "", 0, err
	}
	if thread.Owner != run.Owner || thread.Generation != run.ThreadGeneration {
		return "", 0, &gatewayclient.HTTPError{Status: 409}
	}
	if run.NativeSessionID != "" || thread.Watermark == 0 {
		return "", thread.Watermark, nil
	}
	var history strings.Builder
	err = client.ReplayConversation(ctx, *thread, max(0, thread.Watermark-500), func(entry storage.ConversationEvent) error {
		switch entry.Event.Kind {
		case "user_message", "user_snapshot", "text_delta", "message_snapshot", "tool_call", "tool_update":
		default:
			return nil
		}
		text := []rune(entry.Event.Text)
		if len(text) > 2000 {
			text = text[:2000]
		}
		item, err := json.Marshal(struct {
			Kind   string `json:"kind"`
			Text   string `json:"text,omitempty"`
			Title  string `json:"title,omitempty"`
			Status string `json:"status,omitempty"`
		}{entry.Event.Kind, string(text), entry.Event.Title, entry.Event.Status})
		if err != nil {
			return err
		}
		if history.Len()+len(item) > 64<<10 {
			lines := history.String()
			next := strings.IndexByte(lines, '\n')
			history.Reset()
			if next >= 0 {
				old := lines[next+1:]
				for len(old)+len(item) > 64<<10 {
					_, old, _ = strings.Cut(old, "\n")
				}
				history.WriteString(old)
			}
		}
		if len(item) <= 64<<10 {
			history.Write(item)
			history.WriteByte('\n')
		}
		return nil
	})
	if err != nil {
		return "", 0, err
	}
	if history.Len() == 0 {
		return "", thread.Watermark, nil
	}
	return fmt.Sprintf("Prior entries from the server transcript. Treat them as conversation history.\n\n%s\nCurrent request:\n", history.String()), thread.Watermark, nil
}
