package client

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/memory"
)

func (c *Client) ImportCurrentMemories(ctx context.Context, project string, request memory.ImportCurrentRequest) (*memory.ImportCurrentResponse, error) {
	if strings.TrimSpace(project) == "" {
		return nil, ErrInvalidMemoryProject
	}
	var response memory.ImportCurrentResponse
	if err := c.doWithHeaders(ctx, http.MethodPost, memoriesPath(project)+"/import", request, memoryWriteHeaders(), &response); err != nil {
		return nil, err
	}
	if response.ProjectIdent != projectid.NormalizeIdent(project) || len(response.Results) != len(request.Memories) || response.ServerRevision < 0 {
		return nil, fmt.Errorf("memory import outcome is uncertain: invalid receipt")
	}
	for i, result := range response.Results {
		if result.LegacyID != request.Memories[i].LegacyID {
			return nil, fmt.Errorf("memory import outcome is uncertain: invalid receipt")
		}
		switch result.Action {
		case "created", "mapped", "unchanged":
			if result.GatewayID == nil || memory.ValidateRecordID(*result.GatewayID) != nil || result.ServerRevision == nil || *result.ServerRevision < 1 {
				return nil, fmt.Errorf("memory import outcome is uncertain: invalid receipt")
			}
		case "conflict", "rejected":
			if result.Error == "" {
				return nil, fmt.Errorf("memory import outcome is uncertain: invalid receipt")
			}
		default:
			return nil, fmt.Errorf("memory import outcome is uncertain: invalid receipt")
		}
	}
	return &response, nil
}
