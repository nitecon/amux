package client

import (
	"context"
	"errors"
	"net/http"

	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/memory"
)

// CopyMemory creates new IDs in the destination; an uncertain response must not be retried automatically.
func (c *Client) CopyMemory(ctx context.Context, source string, req memory.CopyRequest) (*memory.CopyResponse, error) {
	if source == "" || source != projectid.NormalizeIdent(source) || req.TargetProject == "" || req.TargetProject != projectid.NormalizeIdent(req.TargetProject) || req.BaseRevision < 0 || (req.GatewayMemoryID != "" && (memory.ValidateRecordID(req.GatewayMemoryID) != nil || req.BaseRevision < 1)) {
		return nil, memory.ErrCopyRequest
	}
	var response memory.CopyResponse
	if err := c.doWithHeaders(ctx, http.MethodPost, memoriesPath(source)+"/copy", req, memoryWriteHeaders(), &response); err != nil {
		return nil, err
	}
	if response.SourceProject != source || response.ProjectIdent != req.TargetProject || response.DryRun != req.DryRun || response.Items == nil || response.Count != len(response.Items) {
		return nil, errors.New("memory copy outcome uncertain: invalid gateway response")
	}
	seen := map[string]bool{}
	seenSources := map[string]bool{}
	for _, item := range response.Items {
		if seenSources[item.SourceID] {
			return nil, errors.New("memory copy outcome uncertain: invalid gateway response")
		}
		seenSources[item.SourceID] = true
		if req.DryRun {
			if memory.ValidateRecordID(item.SourceID) != nil || item.GatewayMemoryID != "" || item.ServerRevision != 0 || (req.GatewayMemoryID != "" && item.SourceID != req.GatewayMemoryID) {
				return nil, errors.New("memory copy outcome uncertain: invalid gateway response")
			}
			continue
		}
		if memory.ValidateRecordID(item.SourceID) != nil || memory.ValidateRecordID(item.GatewayMemoryID) != nil || item.SourceID == item.GatewayMemoryID || item.ServerRevision < 1 || seen[item.GatewayMemoryID] || (req.GatewayMemoryID != "" && item.SourceID != req.GatewayMemoryID) {
			return nil, errors.New("memory copy outcome uncertain: invalid gateway response")
		}
		seen[item.GatewayMemoryID] = true
	}
	if req.GatewayMemoryID != "" && len(response.Items) != 1 {
		return nil, errors.New("memory copy outcome uncertain: invalid gateway response")
	}
	return &response, nil
}
