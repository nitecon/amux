package memory

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
)

type OKFCreateRequest struct {
	Document        string  `json:"document"`
	GatewayMemoryID string  `json:"gateway_memory_id,omitempty"`
	BaseRevision    *int64  `json:"base_gateway_revision,omitempty"`
	DryRun          bool    `json:"dry_run,omitempty"`
	Enrich          bool    `json:"enrich,omitempty"`
	Agent           *string `json:"agent,omitempty"`
	SourceFile      *string `json:"source_file,omitempty"`
	// Source is the authenticated caller recorded on the written record. The
	// gateway handler sets it; it is never read from the wire.
	Source PushSource `json:"-"`
}
type OKFCreateResult struct {
	GatewayMemoryID  string `json:"gateway_memory_id,omitempty"`
	ServerRevision   int64  `json:"server_revision,omitempty"`
	SemanticRevision int64  `json:"semantic_revision"`
	Created          bool   `json:"created"`
	DryRun           bool   `json:"dry_run"`
}

var ErrOKFCreateRequest = errors.New("invalid OKF create request")

// CreateOrBootstrapOKF atomically creates a new current document or replaces
// one explicitly revision-checked plain record with its first semantic snapshot.
func CreateOrBootstrapOKF(ctx context.Context, store *storage.Store, project string, request OKFCreateRequest) (*OKFCreateResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if store == nil || project == "" || project != projectid.NormalizeIdent(project) || len(request.Document) > okfCodecMaxDocumentBytes || !validStoreSource(request.Agent, request.SourceFile) {
		return nil, ErrOKFCreateRequest
	}
	create := request.GatewayMemoryID == ""
	if create && request.BaseRevision != nil || !create && (request.Enrich || request.Agent != nil || request.SourceFile != nil) {
		return nil, ErrOKFCreateRequest
	}
	if !create && (ValidateRecordID(request.GatewayMemoryID) != nil || request.BaseRevision == nil || *request.BaseRevision < 1) {
		return nil, ErrOKFCreateRequest
	}
	concept, err := semanticParseConcept(request.Document)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrOKFCreateRequest, err)
	}
	metadata, _ := concept.fields["x-agent-memory"].(map[string]any)
	if value, ok := metadata["id"].(string); ok && value != "" && (create || value != request.GatewayMemoryID) {
		return nil, fmt.Errorf("%w: document ID must match an existing record; new IDs are assigned by the gateway", ErrOKFCreateRequest)
	}
	scope := "project"
	if project == GlobalScopeIdent {
		scope = "global"
	}
	if value, ok := metadata["scope"].(string); ok && value != scope {
		return nil, fmt.Errorf("%w: document scope differs", ErrOKFCreateRequest)
	}
	if value, ok := metadata["project"].(string); ok && value != project {
		return nil, fmt.Errorf("%w: document project differs", ErrOKFCreateRequest)
	}
	typ := "user"
	if value, ok := metadata["memory_type"].(string); ok && value != "" {
		typ = value
	}
	normalized, err := normalizedGatewayMemoryType(typ, scope == "global")
	if err != nil || normalized != typ {
		return nil, fmt.Errorf("%w: invalid memory type", ErrOKFCreateRequest)
	}
	result := &OKFCreateResult{Created: create, DryRun: request.DryRun, SemanticRevision: 1}
	err = store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		exists, err := tx.ProjectExists(ctx, project)
		if err != nil {
			return err
		}
		if !exists && project != GlobalScopeIdent {
			return ErrRecordNotFound
		}
		var record storage.GatewayMemory
		if !create {
			var found bool
			record, found, err = tx.Memory(ctx, project, request.GatewayMemoryID)
			if err != nil {
				return err
			}
			if !found || record.Tombstone || record.TombstonedAt != nil {
				return ErrRecordNotFound
			}
			if record.ServerRevision != *request.BaseRevision {
				return ErrRecordConflict
			}
			if len(record.OKF) > 0 || record.ConceptHash != nil {
				return ErrDocumentUpdateNeedsOKF
			}
		}
		records := []storage.GatewayMemory{}
		after := ""
		for {
			rows, e := tx.SearchCorpus(ctx, []string{project}, after, 256)
			if e != nil {
				return e
			}
			if len(rows) == 0 {
				break
			}
			for _, row := range rows {
				records = append(records, row.Record)
				after = row.Record.ID
			}
			if len(rows) < 256 {
				break
			}
		}
		id := request.GatewayMemoryID
		if create {
			if request.DryRun {
				id = "00000000-0000-4000-8000-000000000000"
			} else {
				id = uuid.NewString()
			}
		}
		if create {
			record.ID = id
			record.ProjectIdent = project
			record.MemoryType = typ
			record.Content = concept.fields["body"].(string)
		}
		snapshot, err := initialOKFSnapshot(record, project, concept, create)
		if err != nil {
			return err
		}
		updated, err := projectOKFPut(snapshot, concept, records, project)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrOKFCreateRequest, err)
		}
		if request.Enrich {
			updated, _, err = enrichSnapshot(updated, concept.fields["body"].(string))
			if err != nil {
				return fmt.Errorf("%w: %v", ErrOKFCreateRequest, err)
			}
		}
		if create && (request.Agent != nil || request.SourceFile != nil) {
			updated, err = applyStoreMetadata(updated, request.Agent, request.SourceFile)
			if err != nil {
				return fmt.Errorf("%w: %v", ErrOKFCreateRequest, err)
			}
		}
		sum := sha256.Sum256(updated.Raw)
		hash := fmt.Sprintf("%x", sum)
		envelope, err := LegacySnapshotEnvelope(updated, 1)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrOKFCreateRequest, err)
		}
		envelope, err = ProjectLegacyOKFEnvelope(envelope, project)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrOKFCreateRequest, err)
		}
		if err = validateGatewayMemoryOKF(PushItem{OKF: envelope, ConceptHash: &hash}); err != nil {
			return fmt.Errorf("%w: %v", ErrOKFCreateRequest, err)
		}
		root := map[string]json.RawMessage{}
		raw := gatewayMemoryProvenance(record.Provenance)
		if len(raw) > 0 && (json.Unmarshal(raw, &root) != nil || root == nil) {
			root = map[string]json.RawMessage{"_amux_prior_provenance": raw}
		}
		if value, exists := root[currentSnapshotKey]; exists {
			var marker struct {
				Kind string `json:"kind"`
			}
			if json.Unmarshal(value, &marker) == nil && marker.Kind == "legacy-snapshot-v1" {
				return ErrDocumentUpdateNeedsOKF
			}
			// Preserve an unrelated user value occupying the reserved name.
			root = map[string]json.RawMessage{"_amux_prior_provenance": raw}
		}
		state := currentSnapshot{Kind: "legacy-snapshot-v1", GatewayID: id, Project: project, SourceID: id, SnapshotJSON: string(updated.Raw), SemanticHash: hash, SemanticRevision: 1}
		root[currentSnapshotKey], err = json.Marshal(state)
		if err != nil {
			return err
		}
		provenance, err := json.Marshal(root)
		if err != nil {
			return err
		}
		if len(provenance) > OKFMaxEnvelopeBytes {
			return fmt.Errorf("%w: structured memory provenance exceeds byte limit", ErrOKFCreateRequest)
		}
		if request.DryRun {
			if !create {
				result.GatewayMemoryID = id
			}
			return nil
		}
		if !exists && project == GlobalScopeIdent {
			if err = tx.InsertProjectIfMissing(ctx, storage.Project{Ident: project, ChannelName: project, RoomID: project, Kind: "adhoc", CreatedAt: gatewayMemoryNow()}); err != nil {
				return err
			}
		}
		revision, err := nextGatewayMemoryRevision(ctx, tx, project)
		if err != nil {
			return err
		}
		if !create {
			provenance, err = scrubStaleImportBodies(provenance, revision, false)
			if err != nil {
				return err
			}
		}
		now := gatewayMemoryNow()
		record.ID = id
		record.ProjectIdent = project
		record.ServerRevision = revision
		record.Content = concept.fields["body"].(string)
		record.ContentHash = memoryHash(record.Content)
		record.MemoryType = typ
		record.Tags = []string{}
		for _, tag := range concept.fields["tags"].([]any) {
			record.Tags = append(record.Tags, tag.(string))
		}
		record.ConceptHash = &hash
		record.OKF = envelope
		record.Provenance = json.RawMessage(provenance)
		record.SourceAgentID, record.SourceHostname = request.Source.AgentID, request.Source.Hostname
		record.SourceClient, record.SourceClientVersion = request.Source.ClientID, request.Source.ClientVersion
		record.UpdatedAt = now
		if create {
			record.CreatedAt = now
			if err = tx.InsertMemory(ctx, record); err != nil {
				return err
			}
			if err = tx.InitializeMemoryAccess(ctx, project, id, true); err != nil {
				return err
			}
		} else {
			if err = tx.InvalidateMemorySearch(ctx, id); err != nil {
				return err
			}
			if err = tx.UpdateMemory(ctx, record); err != nil {
				return err
			}
		}
		result.GatewayMemoryID = id
		result.ServerRevision = revision
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}
