package memory

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
)

// MoveRequest moves one stable gateway ID to an explicit destination scope.
// GatewayMemoryID is populated from the route, not the request body.
type MoveRequest struct {
	GatewayMemoryID string `json:"-"`
	TargetProject   string `json:"target_project"`
	BaseRevision    int64  `json:"base_gateway_revision"`
	// Source is the authenticated caller recorded on the moved record. The
	// gateway handler sets it; it is never read from the wire.
	Source PushSource `json:"-"`
}

type MoveResponse struct {
	Action          string `json:"action"`
	GatewayMemoryID string `json:"gateway_memory_id"`
	SourceProject   string `json:"source_project"`
	ProjectIdent    string `json:"project_ident"`
	SourceRevision  int64  `json:"source_revision"`
	ServerRevision  int64  `json:"server_revision"`
}

var ErrMoveRequest = errors.New("invalid memory move request")

// Move applies one revision-checked scope move in a single gateway-memory
// transaction. A retry that finds the same ID in the requested destination is
// reported as already_moved without another revision or alias edge.
func Move(ctx context.Context, store *storage.Store, sourceProject string, request MoveRequest) (*MoveResponse, error) {
	rawSource, rawTarget := sourceProject, request.TargetProject
	sourceProject = project.NormalizeIdent(sourceProject)
	targetProject := project.NormalizeIdent(request.TargetProject)
	if store == nil || sourceProject == "" || rawSource != sourceProject || targetProject == "" || rawTarget != targetProject || request.GatewayMemoryID == "" || ValidateRecordID(request.GatewayMemoryID) != nil || request.BaseRevision < 1 {
		return nil, ErrMoveRequest
	}
	response := &MoveResponse{GatewayMemoryID: request.GatewayMemoryID, SourceProject: sourceProject, ProjectIdent: targetProject}
	err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		sourceExists, err := tx.ProjectExists(ctx, sourceProject)
		if err != nil {
			return err
		}
		if !sourceExists {
			return ErrRecordNotFound
		}
		targetExists := false
		if targetProject != GlobalScopeIdent {
			targetExists, err = tx.ProjectExists(ctx, targetProject)
			if err != nil {
				return err
			}
		}
		if targetProject != GlobalScopeIdent && !targetExists {
			return ErrRecordNotFound
		}
		record, found, err := tx.Memory(ctx, sourceProject, request.GatewayMemoryID)
		if err != nil {
			return err
		}
		if !found {
			other, exists, err := tx.MemoryByID(ctx, request.GatewayMemoryID)
			if err != nil {
				return err
			}
			if !exists || other.TombstonedAt != nil || other.Tombstone {
				return ErrRecordNotFound
			}
			if other.ProjectIdent != targetProject {
				return ErrRecordConflict
			}
			sourceClock, err := tx.Revision(ctx, sourceProject)
			if err != nil {
				return err
			}
			response.Action, response.SourceRevision, response.ServerRevision = "already_moved", sourceClock, other.ServerRevision
			return nil
		}
		if record.TombstonedAt != nil || record.Tombstone {
			return ErrRecordNotFound
		}
		if record.ServerRevision != request.BaseRevision {
			return ErrRecordConflict
		}
		if targetProject == GlobalScopeIdent && sourceProject != GlobalScopeIdent {
			if err := tx.InsertProjectIfMissing(ctx, storage.Project{Ident: targetProject, ChannelName: targetProject, RoomID: targetProject, Kind: "adhoc", CreatedAt: gatewayMemoryNow()}); err != nil {
				return err
			}
		}
		if sourceProject == targetProject {
			response.Action, response.SourceRevision, response.ServerRevision = "unchanged", record.ServerRevision, record.ServerRevision
			return nil
		}
		sourceRevision, err := nextGatewayMemoryRevision(ctx, tx, sourceProject)
		if err != nil {
			return err
		}
		targetRevision, err := nextGatewayMemoryRevision(ctx, tx, targetProject)
		if err != nil {
			return err
		}
		moved, err := prepareScopedMove(record, sourceProject, targetProject, targetRevision)
		if err != nil {
			return err
		}
		request.Source.stamp(&moved)
		if err := tx.MoveMemory(ctx, sourceProject, targetProject, record.ID, request.BaseRevision, sourceRevision, targetRevision, moved); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrRecordConflict
			}
			return err
		}
		response.Action, response.SourceRevision, response.ServerRevision = "moved", sourceRevision, targetRevision
		return nil
	})
	if err != nil {
		return nil, err
	}
	return response, nil
}

func prepareScopedMove(record storage.GatewayMemory, sourceProject, targetProject string, targetRevision int64) (storage.GatewayMemory, error) {
	if _, err := normalizedGatewayMemoryType(record.MemoryType, targetProject == GlobalScopeIdent); err != nil {
		return storage.GatewayMemory{}, fmt.Errorf("%w: %v", ErrMoveRequest, err)
	}
	if record.Provenance != nil {
		cleaned, err := scrubStaleImportBodies(gatewayMemoryProvenance(record.Provenance), record.ServerRevision, false)
		if err != nil {
			return storage.GatewayMemory{}, err
		}
		record.Provenance = cleaned
	}
	moved, err := prepareMemoryMove(record, sourceProject, targetProject, targetRevision)
	if err != nil {
		return storage.GatewayMemory{}, err
	}
	if len(record.OKF) != 0 && moved.Provenance != nil {
		cleaned, err := scrubStaleImportBodies(gatewayMemoryProvenance(moved.Provenance), record.ServerRevision, true)
		if err != nil {
			return storage.GatewayMemory{}, err
		}
		moved.Provenance = cleaned
	}
	moved.ServerRevision = targetRevision
	moved.UpdatedAt = time.Now().UnixMilli()
	return moved, nil
}

func prepareMemoryMove(record storage.GatewayMemory, sourceProject, targetProject string, targetRevision int64) (storage.GatewayMemory, error) {
	moved := record
	moved.ProjectIdent = targetProject
	if len(record.OKF) == 0 {
		provenance, err := movePlainImportProvenance(record.Provenance, targetRevision)
		if err != nil {
			return storage.GatewayMemory{}, err
		}
		if provenance != nil {
			moved.Provenance = provenance
		}
		return moved, nil
	}
	if record.ConceptHash == nil {
		return storage.GatewayMemory{}, ErrDocumentUpdateNeedsOKF
	}
	provenance := gatewayMemoryProvenance(record.Provenance)
	var root map[string]json.RawMessage
	if len(provenance) == 0 || json.Unmarshal(provenance, &root) != nil || root == nil {
		return storage.GatewayMemory{}, ErrDocumentUpdateNeedsOKF
	}
	state, snapshot, err := moveCurrentSnapshot(record, sourceProject, root)
	if err != nil {
		return storage.GatewayMemory{}, err
	}
	if state.SemanticRevision == math.MaxInt64 {
		return storage.GatewayMemory{}, fmt.Errorf("memory semantic revision overflow")
	}
	updated, err := moveLegacySnapshot(snapshot, state.SourceID, sourceProject, targetProject, state.SemanticRevision+1)
	if err != nil {
		return storage.GatewayMemory{}, err
	}
	sum := sha256.Sum256(updated.Raw)
	semanticHash := hex.EncodeToString(sum[:])
	envelope, err := LegacySnapshotEnvelope(updated, state.SemanticRevision+1)
	if err != nil {
		return storage.GatewayMemory{}, err
	}
	envelope, err = ProjectLegacyOKFEnvelope(envelope, targetProject)
	if err != nil {
		return storage.GatewayMemory{}, err
	}
	if err := validateGatewayMemoryOKF(PushItem{OKF: envelope, ConceptHash: &semanticHash}); err != nil {
		return storage.GatewayMemory{}, err
	}
	state.Project = targetProject
	state.SnapshotJSON = string(updated.Raw)
	state.SemanticHash = semanticHash
	state.SemanticRevision++
	encodedState, err := json.Marshal(state)
	if err != nil {
		return storage.GatewayMemory{}, err
	}
	root[currentSnapshotKey] = encodedState
	encodedProvenance, err := json.Marshal(root)
	if err != nil {
		return storage.GatewayMemory{}, err
	}
	if len(encodedProvenance) > OKFMaxEnvelopeBytes {
		return storage.GatewayMemory{}, fmt.Errorf("moved memory provenance exceeds byte limit")
	}
	moved.OKF = envelope
	moved.ConceptHash = &semanticHash
	moved.Provenance = json.RawMessage(encodedProvenance)
	return moved, nil
}

func moveCurrentSnapshot(record storage.GatewayMemory, sourceProject string, root map[string]json.RawMessage) (currentSnapshot, *LegacySnapshot, error) {
	state, snapshot, handled, err := currentSnapshotFromProvenance(record, sourceProject, root)
	if err != nil {
		return currentSnapshot{}, nil, fmt.Errorf("%w: %v", ErrDocumentUpdateNeedsOKF, err)
	}
	if !handled || snapshot == nil {
		return currentSnapshot{}, nil, ErrDocumentUpdateNeedsOKF
	}
	return state, snapshot, nil
}

func movePlainImportProvenance(value any, targetRevision int64) (json.RawMessage, error) {
	raw := gatewayMemoryProvenance(value)
	if len(raw) == 0 {
		return nil, nil
	}
	var root map[string]json.RawMessage
	if json.Unmarshal(raw, &root) != nil || root == nil {
		return nil, nil
	}
	importRaw, found := root[importProvenanceKey]
	if !found {
		return nil, nil
	}
	var marker struct {
		Kind string `json:"kind"`
	}
	if json.Unmarshal(importRaw, &marker) != nil || marker.Kind != "agent-memory-import-v1" {
		return nil, nil
	}
	var imported importProvenance
	if json.Unmarshal(importRaw, &imported) != nil || imported.Kind != "agent-memory-import-v1" || imported.Sources == nil {
		return nil, fmt.Errorf("invalid imported memory lifecycle metadata")
	}
	var fields map[string]json.RawMessage
	var sources map[string]json.RawMessage
	if json.Unmarshal(importRaw, &fields) != nil || json.Unmarshal(fields["sources"], &sources) != nil || sources == nil {
		return nil, fmt.Errorf("invalid imported memory lifecycle metadata")
	}
	for key, raw := range sources {
		var stamp map[string]json.RawMessage
		if json.Unmarshal(raw, &stamp) != nil || stamp == nil {
			return nil, fmt.Errorf("invalid imported memory source")
		}
		var metadata map[string]json.RawMessage
		if json.Unmarshal(stamp["metadata"], &metadata) != nil || metadata == nil {
			return nil, fmt.Errorf("invalid imported memory source metadata")
		}
		if _, present := metadata["content_raw"]; present {
			delete(metadata, "content_raw")
			stamp["metadata"], _ = json.Marshal(metadata)
		}
		stamp["gateway_revision"], _ = json.Marshal(targetRevision)
		encoded, err := json.Marshal(stamp)
		if err != nil {
			return nil, err
		}
		sources[key] = encoded
	}
	encoded, err := json.Marshal(sources)
	if err != nil {
		return nil, err
	}
	fields["sources"] = encoded
	encoded, err = json.Marshal(fields)
	if err != nil {
		return nil, err
	}
	root[importProvenanceKey] = encoded
	encoded, err = json.Marshal(root)
	if err != nil {
		return nil, err
	}
	if len(encoded) > OKFMaxEnvelopeBytes {
		return nil, fmt.Errorf("moved memory provenance exceeds byte limit")
	}
	return encoded, nil
}

func moveLegacySnapshot(snapshot *LegacySnapshot, id, sourceProject, targetProject string, semanticRevision int64) (*LegacySnapshot, error) {
	if snapshot == nil || semanticRevision < 1 {
		return nil, ErrMoveRequest
	}
	sum := sha256.Sum256(snapshot.Raw)
	verified, err := ParseLegacySnapshot(snapshot.Raw, hex.EncodeToString(sum[:]))
	if err != nil {
		return nil, err
	}
	fields := verified.Fields
	if err := validateUpdateSnapshotShape(fields); err != nil {
		return nil, err
	}
	var embeddedID, embeddedType, okfType, agentType, embeddedScope string
	var topProject, metadataProject *string
	okf, err := legacyJSONObject(fields["okf"], "okf")
	if err != nil {
		return nil, err
	}
	metadata, err := legacyJSONObject(okf["x-agent-memory"], "okf.x-agent-memory")
	if err != nil {
		return nil, err
	}
	if json.Unmarshal(metadata["id"], &embeddedID) != nil || embeddedID != id || json.Unmarshal(fields["memory_type"], &embeddedType) != nil || json.Unmarshal(metadata["memory_type"], &agentType) != nil || embeddedType != agentType || json.Unmarshal(okf["type"], &okfType) != nil || okfType != "Agent Memory/"+embeddedType || embeddedType == "" {
		return nil, fmt.Errorf("legacy snapshot identity or type differs")
	}
	if err := json.Unmarshal(fields["project"], &topProject); err != nil {
		return nil, fmt.Errorf("legacy snapshot project is invalid")
	}
	if err := json.Unmarshal(metadata["project"], &metadataProject); err != nil || !sameOptionalString(topProject, metadataProject) {
		return nil, fmt.Errorf("legacy snapshot OKF project is invalid")
	}
	if err := json.Unmarshal(metadata["scope"], &embeddedScope); err != nil || !validLegacyOKFScope(embeddedScope, topProject) {
		return nil, fmt.Errorf("legacy snapshot scope is invalid")
	}
	if sourceProject == "" || sourceProject == targetProject {
		return nil, ErrMoveRequest
	}
	oldURI := "memory://unscoped/" + id
	if topProject != nil {
		oldURI = "memory://project/" + *topProject + "/" + id
		if *topProject == GlobalScopeIdent {
			oldURI = "memory://global/" + id
		}
	}
	destinationScope := "project"
	if targetProject == GlobalScopeIdent {
		destinationScope = "global"
	}
	fields["project"] = mustJSONRaw(targetProject)
	fields["content_raw"] = json.RawMessage("null")
	metadata["project"] = mustJSONRaw(targetProject)
	metadata["scope"] = mustJSONRaw(destinationScope)

	var relationships []json.RawMessage
	if err := json.Unmarshal(fields["relationships"], &relationships); err != nil {
		return nil, fmt.Errorf("legacy snapshot relationships are invalid")
	}
	alias := map[string]json.RawMessage{"dst_memory_id": mustJSONRaw(nil), "dst_ref": mustJSONRaw(oldURI), "relation": mustJSONRaw("aliases"), "confidence": mustJSONRaw("asserted"), "producer": mustJSONRaw("agent-memory"), "ordinal": mustJSONRaw(nil), "metadata": mustJSONRaw(map[string]any{})}
	encodedAlias := appendLegacyOrderedObject(nil, alias, []string{"dst_memory_id", "dst_ref", "relation", "confidence", "producer", "ordinal", "metadata"})
	relationships = append(relationships, encodedAlias)
	sort.SliceStable(relationships, func(i, j int) bool {
		left, right := legacyRelationshipOrder(relationships[i]), legacyRelationshipOrder(relationships[j])
		if left.relation != right.relation {
			return left.relation < right.relation
		}
		if left.dstRef != right.dstRef {
			return left.dstRef < right.dstRef
		}
		if left.producer != right.producer {
			return left.producer < right.producer
		}
		return left.ordinal < right.ordinal
	})
	fields["relationships"], err = json.Marshal(relationships)
	if err != nil {
		return nil, err
	}
	fields["verifications"] = json.RawMessage("[]")
	okf["x-agent-memory"] = appendLegacyOrderedObject(nil, metadata, legacyAgentMemoryFieldOrder)
	fields["okf"] = appendLegacyOrderedObject(nil, okf, legacyOKFFieldOrder)
	raw := appendLegacyOrderedObject(nil, fields, legacySnapshotFieldOrder)
	newHash := sha256.Sum256(raw)
	return ParseLegacySnapshot(raw, hex.EncodeToString(newHash[:]))
}

type legacyRelationshipKey struct {
	relation string
	dstRef   string
	producer string
	ordinal  int64
}

func legacyRelationshipOrder(raw json.RawMessage) legacyRelationshipKey {
	var edge struct {
		Relation string `json:"relation"`
		DstRef   string `json:"dst_ref"`
		Producer string `json:"producer"`
		Ordinal  *int64 `json:"ordinal"`
	}
	_ = json.Unmarshal(raw, &edge)
	ordinal := int64(-1)
	if edge.Ordinal != nil {
		ordinal = *edge.Ordinal
	}
	return legacyRelationshipKey{relation: edge.Relation, dstRef: edge.DstRef, producer: edge.Producer, ordinal: ordinal}
}

// MoveCurrentRecord is the authenticated-client domain adapter used by CLI
// commands. It validates the stable ID and explicit scopes before transport.
func MoveCurrentRecord(ctx context.Context, transport interface {
	MoveMemory(context.Context, string, string, string, int64) (*MoveResponse, error)
}, sourceProject, id, targetProject string, baseRevision int64) (*MoveResponse, error) {
	rawSource, rawTarget := sourceProject, targetProject
	source := project.NormalizeIdent(sourceProject)
	target := project.NormalizeIdent(targetProject)
	if transport == nil || source == "" || rawSource != source || target == "" || rawTarget != target || ValidateRecordID(id) != nil || baseRevision < 1 {
		return nil, ErrMoveRequest
	}
	return transport.MoveMemory(ctx, source, id, target, baseRevision)
}
