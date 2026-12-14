package client

import (
	"context"
	"errors"
	"math"
	"net/http"
	"net/url"

	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/memory"
)

type memoryMoveRequest struct {
	TargetProject string `json:"target_project"`
	BaseRevision  int64  `json:"base_gateway_revision"`
}

// MoveMemory transfers one stable memory ID between explicitly named gateway
// scopes using the source record's current revision as a compare-and-swap.
func (c *Client) MoveMemory(ctx context.Context, sourceProject, id, targetProject string, baseRevision int64) (*memory.MoveResponse, error) {
	source := sourceProject
	target := targetProject
	if source == "" || target == "" || source != projectid.NormalizeIdent(source) || target != projectid.NormalizeIdent(target) {
		return nil, ErrInvalidMemoryProject
	}
	if err := memory.ValidateRecordID(id); err != nil {
		return nil, err
	}
	if baseRevision < 1 {
		return nil, memory.ErrMoveRequest
	}
	path := memoriesPath(source) + "/" + url.PathEscape(id) + "/move"
	var response memory.MoveResponse
	if err := c.doWithHeaders(ctx, http.MethodPost, path, memoryMoveRequest{TargetProject: target, BaseRevision: baseRevision}, memoryWriteHeaders(), &response); err != nil {
		return nil, err
	}
	if response.GatewayMemoryID != id || response.SourceProject != source || response.ProjectIdent != target || response.ServerRevision < 1 || response.SourceRevision < 1 || (response.Action != "moved" && response.Action != "already_moved" && response.Action != "unchanged") {
		return nil, errors.New("gateway returned an invalid memory move response")
	}
	return &response, nil
}

// MoveMemoryScope previews by default; a failed apply response is uncertain.
func (c *Client) MoveMemoryScope(ctx context.Context, source string, req memory.MoveScopeRequest) (*memory.MoveScopeResponse, error) {
	if source == "" || source != projectid.NormalizeIdent(source) || req.TargetProject == "" || req.TargetProject != projectid.NormalizeIdent(req.TargetProject) || req.BaseRevision < 0 {
		return nil, memory.ErrMoveRequest
	}
	var response memory.MoveScopeResponse
	if err := c.doWithHeaders(ctx, http.MethodPost, memoriesPath(source)+"/move", req, memoryWriteHeaders(), &response); err != nil {
		return nil, err
	}
	if response.SourceProject != source || response.ProjectIdent != req.TargetProject || response.DryRun == req.Apply || response.Items == nil || response.Count != len(response.Items) {
		return nil, errors.New("memory scope move outcome uncertain: invalid gateway response")
	}
	expectedRevision := req.BaseRevision
	if req.Apply && source != req.TargetProject {
		if int64(response.Count) > math.MaxInt64-expectedRevision {
			return nil, errors.New("memory scope move outcome uncertain: invalid source revision")
		}
		expectedRevision += int64(response.Count)
	}
	if response.SourceRevision != expectedRevision {
		return nil, errors.New("memory scope move outcome uncertain: invalid source revision")
	}
	seen := map[string]bool{}
	for _, item := range response.Items {
		if memory.ValidateRecordID(item.GatewayMemoryID) != nil || seen[item.GatewayMemoryID] || (!req.Apply && item.ServerRevision != 0) || (req.Apply && item.ServerRevision < 1) {
			return nil, errors.New("memory scope move outcome uncertain: invalid gateway response")
		}
		seen[item.GatewayMemoryID] = true
	}
	return &response, nil
}
