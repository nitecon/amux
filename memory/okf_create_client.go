package memory

import (
	"bytes"
	"context"
	"fmt"
	"io"
)

type OKFDocumentTransport interface {
	RecordTransport
	CreateMemoryOKF(context.Context, string, OKFCreateRequest) (*OKFCreateResult, error)
}

// PutOKF uses the verified structured put path or atomically creates/bootstraps
// through the gateway. New gateway IDs are assigned by the gateway.
func PutOKF(ctx context.Context, gateway OKFDocumentTransport, project, target string, expectedSemanticRevision *int64, input io.Reader, dryRun bool) (*OKFPutResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if gateway == nil || input == nil {
		return nil, ErrOKFCreateRequest
	}
	data, err := io.ReadAll(io.LimitReader(input, okfCodecMaxDocumentBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > okfCodecMaxDocumentBytes {
		return nil, fmt.Errorf("OKF document exceeds byte limit")
	}
	request := OKFCreateRequest{Document: string(data), DryRun: dryRun}
	if target != "new" {
		record, err := CurrentRecord(ctx, gateway, project, target)
		if err != nil {
			return nil, err
		}
		if len(record.OKF) > 0 || record.ConceptHash != nil {
			return PutCurrentOKF(ctx, gateway, project, target, expectedSemanticRevision, bytes.NewReader(data), dryRun)
		}
		if expectedSemanticRevision != nil {
			return nil, fmt.Errorf("plain records have no semantic revision")
		}
		request.GatewayMemoryID = record.ID
		base := record.ServerRevision
		request.BaseRevision = &base
	} else if expectedSemanticRevision != nil {
		return nil, fmt.Errorf("expected semantic revision cannot be used for new records")
	}
	created, err := gateway.CreateMemoryOKF(ctx, project, request)
	if err != nil {
		return nil, err
	}
	if created == nil {
		return nil, fmt.Errorf("OKF write outcome uncertain: missing gateway response")
	}
	return &OKFPutResult{GatewayMemoryID: created.GatewayMemoryID, ServerRevision: created.ServerRevision, SemanticRevision: created.SemanticRevision, Created: created.Created, Changed: true, DryRun: created.DryRun}, nil
}
