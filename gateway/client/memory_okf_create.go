package client

import (
	"context"
	"errors"
	"net/http"

	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/memory"
)

// CreateMemoryOKF performs a single create or plain-record bootstrap request.
// An uncertain write must be inspected before retrying.
func (c *Client) CreateMemoryOKF(ctx context.Context, project string, req memory.OKFCreateRequest) (*memory.OKFCreateResult, error) {
	if project == "" || project != projectid.NormalizeIdent(project) || (req.GatewayMemoryID == "" && req.BaseRevision != nil) || (req.GatewayMemoryID != "" && (memory.ValidateRecordID(req.GatewayMemoryID) != nil || req.BaseRevision == nil || *req.BaseRevision < 1 || req.Agent != nil || req.SourceFile != nil)) {
		return nil, memory.ErrOKFCreateRequest
	}
	var wire struct {
		GatewayMemoryID  string `json:"gateway_memory_id"`
		ServerRevision   int64  `json:"server_revision"`
		SemanticRevision int64  `json:"semantic_revision"`
		Created          *bool  `json:"created"`
		DryRun           *bool  `json:"dry_run"`
	}
	if err := c.doWithHeaders(ctx, http.MethodPost, memoriesPath(project)+"/okf-create", req, memoryWriteHeaders(), &wire); err != nil {
		return nil, err
	}
	if wire.Created == nil || wire.DryRun == nil {
		return nil, errors.New("OKF write outcome uncertain: missing gateway outcome flags")
	}
	response := memory.OKFCreateResult{GatewayMemoryID: wire.GatewayMemoryID, ServerRevision: wire.ServerRevision, SemanticRevision: wire.SemanticRevision, Created: *wire.Created, DryRun: *wire.DryRun}
	invalid := response.Created != (req.GatewayMemoryID == "") || response.DryRun != req.DryRun || response.SemanticRevision != 1
	if req.DryRun {
		invalid = invalid || response.ServerRevision != 0 || (response.Created && response.GatewayMemoryID != "") || (!response.Created && response.GatewayMemoryID != req.GatewayMemoryID)
	} else {
		invalid = invalid || response.ServerRevision < 1 || memory.ValidateRecordID(response.GatewayMemoryID) != nil || (!response.Created && response.GatewayMemoryID != req.GatewayMemoryID)
	}
	if invalid {
		return nil, errors.New("OKF write outcome uncertain: invalid gateway response")
	}
	return &response, nil
}
