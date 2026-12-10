package memory

import (
	"context"
	"errors"
	"math"

	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
)

var ErrPruneRequest = errors.New("invalid memory prune request")

type PruneRequest struct {
	OlderThanDays  int64 `json:"older_than_days"`
	MaxAccessCount int64 `json:"max_access_count"`
	Apply          bool  `json:"apply"`
}

type PruneItem struct {
	ID          string `json:"id"`
	AccessCount int64  `json:"access_count"`
	UpdatedAt   int64  `json:"updated_at"`
}

type PruneResponse struct {
	ProjectIdent string      `json:"project_ident"`
	DryRun       bool        `json:"dry_run"`
	Cutoff       int64       `json:"cutoff"`
	Items        []PruneItem `json:"items"`
}

// Prune removes old, unused current memories only when their aggregate access
// baseline is known. Age uses gateway UpdatedAt; importing a record starts a
// new age window. Selection, access checks and physical deletion share one
// transaction, so a concurrent access cannot slip between check and deletion.
func Prune(ctx context.Context, store *storage.Store, project string, req PruneRequest) (*PruneResponse, error) {
	const dayMillis int64 = 24 * 60 * 60 * 1000
	if store == nil || project == "" || project != projectid.NormalizeIdent(project) || req.OlderThanDays < 1 || req.OlderThanDays > math.MaxInt64/dayMillis || req.MaxAccessCount < 0 {
		return nil, ErrPruneRequest
	}
	result := &PruneResponse{ProjectIdent: project, DryRun: !req.Apply, Cutoff: gatewayMemoryNow() - req.OlderThanDays*dayMillis, Items: []PruneItem{}}
	err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		after := ""
		for {
			rows, err := tx.SearchCorpus(ctx, []string{project}, after, 256)
			if err != nil {
				return err
			}
			for _, row := range rows {
				record := row.Record
				after = record.ID
				if record.UpdatedAt >= result.Cutoff {
					continue
				}
				hidden, err := importedSuperseded(record)
				if err != nil {
					return err
				}
				if hidden {
					continue
				}
				access, found, err := tx.MemoryAccess(ctx, project, record.ID)
				if err != nil {
					return err
				}
				if !found || !access.BaselineKnown || access.Count > req.MaxAccessCount {
					continue
				}
				result.Items = append(result.Items, PruneItem{ID: record.ID, AccessCount: access.Count, UpdatedAt: record.UpdatedAt})
				if req.Apply {
					revision, err := nextGatewayMemoryRevision(ctx, tx, project)
					if err != nil {
						return err
					}
					if err = tx.DeleteMemory(ctx, project, record.ID, revision); err != nil {
						return err
					}
				}
			}
			if len(rows) < 256 {
				return nil
			}
		}
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}
