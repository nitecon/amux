package client

import (
	"context"
	"net/url"
	"strconv"
)

// ServerLogs returns up to lines of the server's newest log events, oldest
// first, as JSON lines. contains keeps only the events that hold the text.
func (c *Client) ServerLogs(ctx context.Context, lines int, contains string) ([]string, error) {
	query := url.Values{"lines": {strconv.Itoa(lines)}}
	if contains != "" {
		query.Set("contains", contains)
	}
	var response struct {
		Lines []string `json:"lines"`
	}
	if err := c.do(ctx, "GET", "/v1/gateway-logs?"+query.Encode(), nil, nil, &response); err != nil {
		return nil, err
	}
	return response.Lines, nil
}
