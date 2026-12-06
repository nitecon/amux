package client

import (
	"context"
	"net/http"

	"github.com/nitecon/amux/memory"
)

// MemoryProjects reads the gateway's durable-memory scope inventory.
func (c *Client) MemoryProjects(ctx context.Context) (*memory.ProjectsResponse, error) {
	var response memory.ProjectsResponse
	err := c.do(ctx, http.MethodGet, "/v1/memories/projects", nil, nil, &response)
	return &response, err
}
