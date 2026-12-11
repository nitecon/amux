package memory

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
)

// CopyRequest selects either one revision-checked record or a scope-clock
// checked snapshot of all active, non-superseded records.
type CopyRequest struct {
	GatewayMemoryID string `json:"gateway_memory_id,omitempty"`
	TargetProject   string `json:"target_project"`
	BaseRevision    int64  `json:"base_gateway_revision"`
	DryRun          bool   `json:"dry_run,omitempty"`
	// Source is the authenticated caller recorded on each copy. The gateway
	// handler sets it; it is never read from the wire.
	Source PushSource `json:"-"`
}
type CopyItem struct {
	SourceID        string `json:"source_id"`
	GatewayMemoryID string `json:"gateway_memory_id,omitempty"`
	ServerRevision  int64  `json:"server_revision,omitempty"`
}
type CopyResponse struct {
	SourceProject string     `json:"source_project"`
	ProjectIdent  string     `json:"project_ident"`
	DryRun        bool       `json:"dry_run"`
	Count         int        `json:"count"`
	Items         []CopyItem `json:"items"`
}

var ErrCopyRequest = errors.New("invalid memory copy request")

// Copy atomically creates distinct current memories without changing sources.
func Copy(ctx context.Context, store *storage.Store, source string, req CopyRequest) (*CopyResponse, error) {
	target := project.NormalizeIdent(req.TargetProject)
	if store == nil || source == "" || source != project.NormalizeIdent(source) || target == "" || target != req.TargetProject || req.BaseRevision < 0 || (req.GatewayMemoryID != "" && (ValidateRecordID(req.GatewayMemoryID) != nil || req.BaseRevision < 1)) {
		return nil, ErrCopyRequest
	}
	result := &CopyResponse{SourceProject: source, ProjectIdent: target, DryRun: req.DryRun, Items: []CopyItem{}}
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
		records := []storage.GatewayMemory{}
		if req.GatewayMemoryID != "" {
			record, found, err := tx.Memory(ctx, source, req.GatewayMemoryID)
			if err != nil {
				return err
			}
			if !found || record.Tombstone || record.TombstonedAt != nil {
				return ErrRecordNotFound
			}
			if record.ServerRevision != req.BaseRevision {
				return ErrRecordConflict
			}
			records = append(records, record)
		} else {
			clock, err := tx.Revision(ctx, source)
			if err != nil {
				return err
			}
			if clock != req.BaseRevision {
				return ErrRecordConflict
			}
			after := ""
			for {
				rows, err := tx.SearchCorpus(ctx, []string{source}, after, 256)
				if err != nil {
					return err
				}
				if len(rows) == 0 {
					break
				}
				for _, row := range rows {
					after = row.Record.ID
					hidden, err := importedSuperseded(row.Record)
					if err != nil {
						return err
					}
					if !hidden {
						records = append(records, row.Record)
					}
				}
				if len(rows) < 256 {
					break
				}
			}
		}
		if target == GlobalScopeIdent && !req.DryRun {
			if err := tx.InsertProjectIfMissing(ctx, storage.Project{Ident: target, ChannelName: target, RoomID: target, Kind: "adhoc", CreatedAt: gatewayMemoryNow()}); err != nil {
				return err
			}
		}
		for _, record := range records {
			if _, err := normalizedGatewayMemoryType(record.MemoryType, target == GlobalScopeIdent); err != nil {
				return fmt.Errorf("%w: %v", ErrCopyRequest, err)
			}
			rev := int64(1)
			id := record.ID // Preview validates without generating a destination identity.
			if !req.DryRun {
				var err error
				rev, err = nextGatewayMemoryRevision(ctx, tx, target)
				if err != nil {
					return err
				}
				id = uuid.NewString()
			}
			copied, err := prepareMemoryCopy(record, target, rev, id)
			if err != nil {
				return err
			}
			copied.SourceAgentID, copied.SourceHostname = req.Source.AgentID, req.Source.Hostname
			copied.SourceClient, copied.SourceClientVersion = req.Source.ClientID, req.Source.ClientVersion
			if req.DryRun {
				result.Items = append(result.Items, CopyItem{SourceID: record.ID})
				continue
			}
			if err = tx.InsertMemory(ctx, copied); err != nil {
				return err
			}
			if err = tx.InitializeMemoryAccess(ctx, target, copied.ID, true); err != nil {
				return err
			}
			result.Items = append(result.Items, CopyItem{SourceID: record.ID, GatewayMemoryID: copied.ID, ServerRevision: rev})
		}
		result.Count = len(result.Items)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func prepareMemoryCopy(source storage.GatewayMemory, target string, revision int64, id string) (storage.GatewayMemory, error) {
	var sourceSnapshot *LegacySnapshot
	var originalRoot map[string]json.RawMessage
	if json.Unmarshal(gatewayMemoryProvenance(source.Provenance), &originalRoot) == nil && originalRoot != nil {
		var marker struct {
			Kind string `json:"kind"`
		}
		if raw, ok := originalRoot[importProvenanceKey]; ok && json.Unmarshal(raw, &marker) == nil && marker.Kind == "agent-memory-import-v1" {
			var state importProvenance
			if json.Unmarshal(raw, &state) != nil || len(state.Sources) == 0 {
				return storage.GatewayMemory{}, fmt.Errorf("invalid source import metadata")
			}
		}
		marker.Kind = ""
		if raw, ok := originalRoot[currentSnapshotKey]; ok && json.Unmarshal(raw, &marker) == nil && marker.Kind == "legacy-snapshot-v1" && len(source.OKF) == 0 {
			return storage.GatewayMemory{}, ErrDocumentUpdateNeedsOKF
		}
	}
	if len(source.OKF) > 0 || source.ConceptHash != nil {
		var root map[string]json.RawMessage
		if json.Unmarshal(gatewayMemoryProvenance(source.Provenance), &root) != nil || root == nil {
			return storage.GatewayMemory{}, ErrDocumentUpdateNeedsOKF
		}
		_, snapshot, err := moveCurrentSnapshot(source, source.ProjectIdent, root)
		if err != nil {
			return storage.GatewayMemory{}, err
		}
		sourceSnapshot = snapshot
	}
	copied := source
	copied.ID = id
	copied.ProjectIdent = target
	copied.ServerRevision = revision
	copied.Tags = append([]string(nil), source.Tags...)
	copied.Tombstone = false
	copied.TombstonedAt = nil
	now := time.Now().UTC()
	millis := now.UnixMilli()
	copied.CreatedAt = millis
	copied.UpdatedAt = millis
	copied.ClientCreatedAt = &millis
	copied.ClientUpdatedAt = &millis
	snapshot, err := copySnapshot(source, sourceSnapshot, copied.ID, target, now)
	if err != nil {
		return storage.GatewayMemory{}, err
	}
	sum := sha256.Sum256(snapshot.Raw)
	hash := fmt.Sprintf("%x", sum)
	envelope, err := LegacySnapshotEnvelope(snapshot, 1)
	if err != nil {
		return storage.GatewayMemory{}, err
	}
	envelope, err = ProjectLegacyOKFEnvelope(envelope, target)
	if err != nil {
		return storage.GatewayMemory{}, err
	}
	if err = validateGatewayMemoryOKF(PushItem{OKF: envelope, ConceptHash: &hash}); err != nil {
		return storage.GatewayMemory{}, err
	}
	clean := RecallRecord(source)
	provenance := gatewayMemoryProvenance(clean.Provenance)
	root := map[string]json.RawMessage{}
	if len(provenance) > 0 && string(provenance) != "null" {
		if json.Unmarshal(provenance, &root) != nil || root == nil {
			root = map[string]json.RawMessage{"_amux_copy_source_provenance": provenance}
		}
	}
	_, currentCollision := root[currentSnapshotKey]
	_, importCollision := root[importProvenanceKey]
	if currentCollision || importCollision {
		// Preserve opaque user data even when it occupies a reserved name.
		root = map[string]json.RawMessage{"_amux_copy_source_provenance": provenance}
	}
	state := currentSnapshot{Kind: "legacy-snapshot-v1", GatewayID: copied.ID, Project: target, SourceID: copied.ID, SnapshotJSON: string(snapshot.Raw), SemanticHash: hash, SemanticRevision: 1}
	root[currentSnapshotKey], err = json.Marshal(state)
	if err != nil {
		return storage.GatewayMemory{}, err
	}
	raw, err := json.Marshal(root)
	if err != nil {
		return storage.GatewayMemory{}, err
	}
	if len(raw) > OKFMaxEnvelopeBytes {
		return storage.GatewayMemory{}, fmt.Errorf("copied memory provenance exceeds byte limit")
	}
	copied.Provenance = json.RawMessage(raw)
	copied.OKF = envelope
	copied.ConceptHash = &hash
	return copied, nil
}
