package client

import (
	"context"
	"errors"
	"net/http"

	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/memory"
)

func (c *Client) PruneMemories(ctx context.Context, project string, req memory.PruneRequest) (*memory.PruneResponse, error) {
	if project == "" || project != projectid.NormalizeIdent(project) || req.OlderThanDays < 1 || req.MaxAccessCount < 0 {
		return nil, memory.ErrPruneRequest
	}
	var result memory.PruneResponse
	if err := c.do(ctx, http.MethodPost, memoriesPath(project)+"/prune", req, nil, &result); err != nil {
		return nil, err
	}
	if result.ProjectIdent != project || result.DryRun != !req.Apply || result.Items == nil {
		return nil, errors.New("memory prune outcome uncertain: invalid gateway response")
	}
	seen := map[string]bool{}
	for _, item := range result.Items {
		if memory.ValidateRecordID(item.ID) != nil || seen[item.ID] || item.AccessCount < 0 || item.AccessCount > req.MaxAccessCount || item.UpdatedAt >= result.Cutoff {
			return nil, errors.New("memory prune outcome uncertain: invalid gateway response")
		}
		seen[item.ID] = true
	}
	return &result, nil
}
