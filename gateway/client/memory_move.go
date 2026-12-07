package client

import (
	"context"
	"errors"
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
	if err := c.do(ctx, http.MethodPost, path, memoryMoveRequest{TargetProject: target, BaseRevision: baseRevision}, nil, &response); err != nil {
		return nil, err
	}
	if response.GatewayMemoryID != id || response.SourceProject != source || response.ProjectIdent != target || response.ServerRevision < 1 || response.SourceRevision < 1 || (response.Action != "moved" && response.Action != "already_moved" && response.Action != "unchanged") {
		return nil, errors.New("gateway returned an invalid memory move response")
	}
	return &response, nil
}
