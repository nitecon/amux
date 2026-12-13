package memory

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"

	"github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
)

// MoveScopeRequest requires the observed source scope clock. Apply defaults to preview.
type MoveScopeRequest struct {
	TargetProject string `json:"target_project"`
	BaseRevision  int64  `json:"base_scope_revision"`
	Apply         bool   `json:"apply"`
	// Source is the authenticated caller recorded on each moved record. The
	// gateway handler sets it; it is never read from the wire.
	Source PushSource `json:"-"`
}
type MoveScopeItem struct {
	GatewayMemoryID string `json:"gateway_memory_id"`
	ServerRevision  int64  `json:"server_revision,omitempty"`
}
type MoveScopeResponse struct {
	SourceProject  string          `json:"source_project"`
	ProjectIdent   string          `json:"project_ident"`
	DryRun         bool            `json:"dry_run"`
	SourceRevision int64           `json:"source_revision"`
	Count          int             `json:"count"`
	Items          []MoveScopeItem `json:"items"`
}

// MoveScope moves all current rows atomically. A stale scope clock conflicts,
// including after a successful move whose acknowledgement was lost.
func MoveScope(ctx context.Context, store *storage.Store, source string, req MoveScopeRequest) (*MoveScopeResponse, error) {
	target := project.NormalizeIdent(req.TargetProject)
	if store == nil || source == "" || source != project.NormalizeIdent(source) || target == "" || target != req.TargetProject || req.BaseRevision < 0 {
		return nil, ErrMoveRequest
	}
	result := &MoveScopeResponse{SourceProject: source, ProjectIdent: target, DryRun: !req.Apply, Items: []MoveScopeItem{}}
	err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		exists, err := tx.ProjectExists(ctx, source)
		if err != nil {
			return err
		}
		if !exists {
			return ErrRecordNotFound
		}
		if target != GlobalScopeIdent {
			exists, err = tx.ProjectExists(ctx, target)
			if err != nil {
				return err
			}
			if !exists {
				return ErrRecordNotFound
			}
		}
		sourceClock, err := tx.Revision(ctx, source)
		if err != nil {
			return err
		}
		if sourceClock != req.BaseRevision {
			return ErrRecordConflict
		}
		result.SourceRevision = sourceClock
		var records []storage.GatewayMemory
		after := ""
		for {
			rows, err := tx.SearchCorpus(ctx, []string{source}, after, 256)
			if err != nil {
				return err
			}
			for _, row := range rows {
				records = append(records, row.Record)
				after = row.Record.ID
			}
			if len(rows) < 256 {
				break
			}
		}
		if source == target {
			for _, record := range records {
				item := MoveScopeItem{GatewayMemoryID: record.ID}
				if req.Apply {
					item.ServerRevision = record.ServerRevision
				}
				result.Items = append(result.Items, item)
			}
			result.Count = len(result.Items)
			return nil
		}
		targetClock, err := tx.Revision(ctx, target)
		if err != nil {
			return err
		}
		if int64(len(records)) > math.MaxInt64-sourceClock || int64(len(records)) > math.MaxInt64-targetClock {
			return fmt.Errorf("memory scope revision exhausted")
		}
		if req.Apply && len(records) > 0 && target == GlobalScopeIdent {
			if err := tx.InsertProjectIfMissing(ctx, storage.Project{Ident: target, ChannelName: target, RoomID: target, Kind: "adhoc", CreatedAt: gatewayMemoryNow()}); err != nil {
				return err
			}
		}
		for _, record := range records {
			sourceClock++
			targetClock++
			moved, err := prepareScopedMove(record, source, target, targetClock)
			if err != nil {
				return err
			}
			req.Source.stamp(&moved)
			item := MoveScopeItem{GatewayMemoryID: record.ID}
			if req.Apply {
				err = tx.MoveMemory(ctx, source, target, record.ID, record.ServerRevision, sourceClock, targetClock, moved)
				if errors.Is(err, sql.ErrNoRows) {
					return ErrRecordConflict
				}
				if err != nil {
					return err
				}
				item.ServerRevision = targetClock
			}
			result.Items = append(result.Items, item)
		}
		if req.Apply {
			result.SourceRevision = sourceClock
		}
		result.Count = len(result.Items)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}
