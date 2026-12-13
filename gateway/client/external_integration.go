package client

import (
	"context"
	"net/http"
	"net/url"

	"github.com/nitecon/amux/storage"
)

func (c *Client) IntegrationCandidates(ctx context.Context, project string) ([]storage.IntegrationCandidate, error) {
	var items []storage.IntegrationCandidate
	err := c.do(ctx, http.MethodGet, "/v1/projects/"+url.PathEscape(project)+"/integration-candidates", nil, nil, &items)
	return items, err
}

func (c *Client) RecordExternalIntegration(ctx context.Context, project string, candidate storage.IntegrationCandidate, tip string) error {
	report := struct {
		storage.IntegrationCandidate
		Tip string `json:"tip"`
	}{candidate, tip}
	return c.do(ctx, http.MethodPut, taskPath(project)+"/"+url.PathEscape(candidate.TaskID)+"/external-integration", report, nil, nil)
}
