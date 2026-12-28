package client

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/worker/identity/agent"
)

// ResolveProjectMessage marks the requested message resolved as the bound
// native session. Use the root message ID to resolve its inbox thread. If the
// outcome is uncertain, inspect the thread before deciding whether to retry.
func (c *Client) ResolveProjectMessage(ctx context.Context, project string, messageID int64, origin agent.Origin) (bool, error) {
	project = projectid.NormalizeIdent(project)
	if project == "" {
		return false, fmt.Errorf("project is required")
	}
	if messageID <= 0 {
		return false, fmt.Errorf("message ID must be positive")
	}
	actor, err := agent.NormalizeOrigin(&origin)
	if err != nil {
		return false, err
	}
	headers := http.Header{"X-Agent-Id": []string{actor.SessionID}}
	path := "/v1/projects/" + url.PathEscape(project) + "/messages/" + strconv.FormatInt(messageID, 10) + "/resolve"
	var response struct {
		Changed *bool `json:"changed"`
	}
	if err := c.doTaskGoalLimitWithHeaders(ctx, http.MethodPost, path, nil, actor, nil, &response, 5<<20, headers); err != nil {
		return false, fmt.Errorf("message resolution not confirmed; inspect the thread before retrying: %w", err)
	}
	if response.Changed == nil {
		return false, fmt.Errorf("message resolution response is uncertain; inspect the thread before retrying")
	}
	return *response.Changed, nil
}
