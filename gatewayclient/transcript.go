package gatewayclient

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"

	"github.com/nitecon/amux/storage"
)

// ReplayConversation reads exactly through the captured server watermark.
// Events appended concurrently belong to the live stream after that cursor.
func (c *Client) ReplayConversation(ctx context.Context, thread storage.Conversation, after int64, consume func(storage.ConversationEvent) error) error {
	if thread.Generation < 1 || after < 0 || after > thread.Watermark {
		return fmt.Errorf("invalid transcript watermark")
	}
	for after < thread.Watermark {
		page, err := c.ConversationEventsAt(ctx, thread.ProjectIdent, thread.ID, thread.Generation, after, 100)
		if err != nil {
			return err
		}
		if len(page) == 0 {
			return fmt.Errorf("gateway transcript stopped at sequence %d before watermark %d", after, thread.Watermark)
		}
		for _, event := range page {
			if event.Sequence != after+1 || event.ConversationID != thread.ID {
				return fmt.Errorf("gateway transcript has a gap after sequence %d", after)
			}
			if event.Sequence > thread.Watermark {
				return nil
			}
			if err := consume(event); err != nil {
				return err
			}
			after = event.Sequence
		}
	}
	return nil
}

func (c *Client) ConversationApprovals(ctx context.Context, project string) ([]storage.ConversationApproval, error) {
	var result []storage.ConversationApproval
	err := c.do(ctx, http.MethodGet, "/v1/projects/"+url.PathEscape(project)+"/conversation-approvals", nil, nil, &result)
	return result, err
}

// ExportConversation streams one committed transcript snapshot as JSON Lines.
func (c *Client) ExportConversation(ctx context.Context, project, id string, dst io.Writer) error {
	thread, err := c.Conversation(ctx, project, id)
	if err != nil {
		return err
	}
	if thread.ProjectIdent != project || thread.ID != id {
		return fmt.Errorf("gateway returned a different conversation")
	}
	encoder := json.NewEncoder(dst)
	return c.ReplayConversation(ctx, *thread, 0, func(event storage.ConversationEvent) error {
		return encoder.Encode(event)
	})
}
