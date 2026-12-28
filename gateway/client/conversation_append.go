package client

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/conversation"
	"github.com/nitecon/amux/worker/identity/agent"
)

var ErrConversationReset = errors.New("server restarted the standalone conversation")

func (c *Client) AppendConversation(ctx context.Context, project, id string, origin agent.Origin, input conversation.Append) (int64, error) {
	target, _ := url.Parse(c.base + conversationPath(project, id) + "/append")
	if target.Scheme == "https" {
		target.Scheme = "wss"
	} else {
		target.Scheme = "ws"
	}
	conn, rsp, err := websocket.Dial(ctx, target.String(), &websocket.DialOptions{HTTPClient: c.http, HTTPHeader: c.headers(&origin)})
	if err != nil {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		if credentialErr := manifestError(err); credentialErr != nil {
			return 0, credentialErr
		}
		if rsp != nil {
			return 0, &HTTPError{Status: rsp.StatusCode}
		}
		return 0, ErrUnavailable
	}
	defer conn.CloseNow()
	if err := wsjson.Write(ctx, conn, input); err != nil {
		return 0, appendTransportError(ctx)
	}
	var receipt conversation.AppendReceipt
	if err := wsjson.Read(ctx, conn, &receipt); err != nil {
		return 0, appendTransportError(ctx)
	}
	if receipt.ID != input.ID || receipt.Generation != input.Generation {
		return 0, fmt.Errorf("gateway acknowledged a different transcript append")
	}
	if receipt.Status != http.StatusOK {
		return 0, &HTTPError{Status: receipt.Status}
	}
	if receipt.Sequence < 1 {
		return 0, fmt.Errorf("gateway did not return a transcript sequence")
	}
	return receipt.Sequence, nil
}

func appendTransportError(ctx context.Context) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return ErrUnavailable
}

func (c *Client) ConversationEvents(ctx context.Context, project, id string, after int64, limit int) ([]storage.ConversationEvent, error) {
	return c.ConversationEventsAt(ctx, project, id, 0, after, limit)
}

func (c *Client) ConversationEventsAt(ctx context.Context, project, id string, generation, after int64, limit int) ([]storage.ConversationEvent, error) {
	values := url.Values{"after": {fmt.Sprint(after)}, "limit": {fmt.Sprint(limit)}}
	if generation > 0 {
		values.Set("generation", fmt.Sprint(generation))
	}
	var result []storage.ConversationEvent
	err := c.do(ctx, http.MethodGet, conversationPath(project, id)+"/events?"+values.Encode(), nil, nil, &result)
	return result, err
}

func (c *Client) ResetConversation(ctx context.Context, project, id string, generation int64, origin agent.Origin) (*storage.Conversation, error) {
	var result storage.Conversation
	err := c.do(ctx, http.MethodPost, conversationPath(project, id)+"/reset", map[string]int64{"generation": generation}, &origin, &result)
	return &result, err
}

// ConversationEventsBefore returns the page that ends just before a sequence,
// in ascending order. Start at the watermark plus one to read the tail.
func (c *Client) ConversationEventsBefore(ctx context.Context, project, id string, generation, before int64, limit int) ([]storage.ConversationEvent, error) {
	values := url.Values{"before": {fmt.Sprint(before)}, "limit": {fmt.Sprint(limit)}}
	if generation > 0 {
		values.Set("generation", fmt.Sprint(generation))
	}
	var result []storage.ConversationEvent
	err := c.do(ctx, http.MethodGet, conversationPath(project, id)+"/events?"+values.Encode(), nil, nil, &result)
	return result, err
}
