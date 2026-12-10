package memory

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"

	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
)

const currentSnapshotKey = "_amux_memory_current"

// currentSnapshot stores only the current semantic state, not a revision log.
type currentSnapshot struct {
	Kind             string `json:"kind"`
	GatewayID        string `json:"gateway_id"`
	Project          string `json:"project"`
	SourceID         string `json:"source_id"`
	SnapshotJSON     string `json:"snapshot_json"`
	SemanticHash     string `json:"semantic_hash"`
	SemanticRevision int64  `json:"semantic_revision"`
}

func updateStructuredCurrent(ctx context.Context, gateway RecordTransport, project string, record storage.GatewayMemory, content, memoryType *string, tags *[]string) (PushResult, bool, error) {
	var root map[string]json.RawMessage
	if json.Unmarshal(gatewayMemoryProvenance(record.Provenance), &root) != nil || root == nil {
		return PushResult{}, false, nil
	}
	state, snapshot, handled, err := currentSnapshotFromProvenance(record, project, root)
	if err != nil {
		return PushResult{}, true, fmt.Errorf("%w: %v", ErrDocumentUpdateNeedsOKF, err)
	}
	if !handled {
		return PushResult{}, false, nil
	}
	if snapshot == nil {
		return PushResult{}, true, ErrDocumentUpdateNeedsOKF
	}
	if memoryType != nil {
		_, err := normalizedGatewayMemoryType(*memoryType, project == GlobalScopeIdent)
		if err != nil {
			return PushResult{}, true, err
		}
	}
	if tags != nil {
		value := cleanGatewayMemoryTags(*tags)
		tags = &value
	}
	updated, changed, err := UpdateLegacySnapshot(snapshot, content, memoryType, tags)
	if err != nil {
		return PushResult{}, true, err
	}
	if !changed {
		id, revision, hash := record.ID, record.ServerRevision, record.ContentHash
		return PushResult{Action: "unchanged", GatewayMemoryID: &id, ServerRevision: &revision, ContentHash: &hash}, true, nil
	}
	if state.SemanticRevision == math.MaxInt64 {
		return PushResult{}, true, fmt.Errorf("semantic revision overflow")
	}
	state.SemanticRevision++
	state.SnapshotJSON = string(updated.Raw)
	sum := sha256.Sum256(updated.Raw)
	state.SemanticHash = fmt.Sprintf("%x", sum)
	envelope, err := LegacySnapshotEnvelope(updated, state.SemanticRevision)
	if err != nil {
		return PushResult{}, true, err
	}
	envelope, err = ProjectLegacyOKFEnvelope(envelope, project)
	if err != nil {
		return PushResult{}, true, err
	}
	if err := validateGatewayMemoryOKF(PushItem{OKF: envelope, ConceptHash: &state.SemanticHash}); err != nil {
		return PushResult{}, true, err
	}
	currentRaw, err := json.Marshal(state)
	if err != nil {
		return PushResult{}, true, err
	}
	root[currentSnapshotKey] = currentRaw
	provenance, err := json.Marshal(root)
	if err != nil {
		return PushResult{}, true, err
	}
	if len(provenance) > OKFMaxEnvelopeBytes {
		return PushResult{}, true, fmt.Errorf("structured memory provenance exceeds byte limit")
	}
	var body, typ string
	var snapshotTags []string
	if json.Unmarshal(updated.Fields["body"], &body) != nil || json.Unmarshal(updated.Fields["memory_type"], &typ) != nil || json.Unmarshal(updated.Fields["tags"], &snapshotTags) != nil {
		return PushResult{}, true, fmt.Errorf("updated snapshot fields are invalid")
	}
	// Preserve current tag order when tags were omitted; snapshots sort tags.
	actualTags := record.Tags
	if tags != nil {
		actualTags = *tags
	}
	base := record.ServerRevision
	item := PushItem{GatewayMemoryID: &record.ID, BaseRevision: &base, ProjectIdent: &project, Content: &body, MemoryType: &typ, Tags: &actualTags, ConceptHash: &state.SemanticHash, OKF: envelope, Provenance: provenance, ClientCreatedAt: record.ClientCreatedAt, ClientUpdatedAt: record.ClientUpdatedAt}
	result, err := pushCurrent(ctx, gateway, project, recordPushSource(record), item)
	return result, true, err
}

func verifiedCurrentSnapshot(record storage.GatewayMemory, project string, state currentSnapshot) (*LegacySnapshot, error) {
	if record.ProjectIdent != project || record.ServerRevision < 1 || record.TombstonedAt != nil || record.Tombstone || record.ContentHash != memoryHash(record.Content) {
		return nil, fmt.Errorf("invalid scoped current record")
	}
	if state.SemanticRevision < 1 || record.ConceptHash == nil || *record.ConceptHash != state.SemanticHash || len(record.OKF) == 0 {
		return nil, fmt.Errorf("missing or mismatched semantic identity")
	}
	snapshot, err := ParseLegacySnapshot([]byte(state.SnapshotJSON), state.SemanticHash)
	if err != nil {
		return nil, err
	}
	var body, typ string
	var tags []string
	if json.Unmarshal(snapshot.Fields["body"], &body) != nil || json.Unmarshal(snapshot.Fields["memory_type"], &typ) != nil || json.Unmarshal(snapshot.Fields["tags"], &tags) != nil {
		return nil, fmt.Errorf("snapshot has incompatible current fields")
	}
	var identity struct {
		AgentMemory struct {
			ID string `json:"id"`
		} `json:"x-agent-memory"`
	}
	if json.Unmarshal(snapshot.Fields["okf"], &identity) != nil || identity.AgentMemory.ID != state.SourceID || ValidateRecordID(state.SourceID) != nil {
		return nil, fmt.Errorf("snapshot source identity differs")
	}
	normalized, err := normalizedGatewayMemoryType(typ, project == GlobalScopeIdent)
	if err != nil || normalized != record.MemoryType || body != record.Content || !equalImportTags(tags, record.Tags) {
		return nil, fmt.Errorf("snapshot and current record differ")
	}
	envelope, err := LegacySnapshotEnvelope(snapshot, state.SemanticRevision)
	if err != nil {
		return nil, err
	}
	// The envelope is already validated and normalized. Projecting an unchanged
	// scope would render and validate the same document a second time.
	var scope struct {
		AgentMemory struct {
			Scope   string `json:"scope"`
			Project string `json:"project"`
		} `json:"x-agent-memory"`
	}
	matchingScope := json.Unmarshal(snapshot.Fields["okf"], &scope) == nil && scope.AgentMemory.Project == project &&
		((project == GlobalScopeIdent && scope.AgentMemory.Scope == "global") ||
			(project != "" && project != GlobalScopeIdent && projectid.NormalizeIdent(project) == project && scope.AgentMemory.Scope == "project"))
	if !matchingScope {
		envelope, err = ProjectLegacyOKFEnvelope(envelope, project)
		if err != nil {
			return nil, err
		}
	}
	if !memoryOKFMatches(PushItem{OKF: envelope}, record) {
		return nil, fmt.Errorf("stored OKF and snapshot differ")
	}
	return snapshot, nil
}

// currentSnapshotFromProvenance selects the verified current source snapshot
// shared by structured edits, moves, and lifecycle projection. handled is
// false for ordinary records that have no recognized imported snapshot.
func currentSnapshotFromProvenance(record storage.GatewayMemory, project string, root map[string]json.RawMessage) (currentSnapshot, *LegacySnapshot, bool, error) {
	var state currentSnapshot
	if raw, found := root[currentSnapshotKey]; found {
		if json.Unmarshal(raw, &state) != nil || state.Kind != "legacy-snapshot-v1" || state.GatewayID != record.ID || state.Project != project {
			return currentSnapshot{}, nil, true, ErrDocumentUpdateNeedsOKF
		}
		snapshot, err := verifiedCurrentSnapshot(record, project, state)
		return state, snapshot, true, err
	}
	var imported importProvenance
	if json.Unmarshal(root[importProvenanceKey], &imported) != nil || imported.Kind != "agent-memory-import-v1" || imported.Sources == nil {
		return currentSnapshot{}, nil, false, nil
	}
	found := false
	for _, stamp := range imported.Sources {
		if stamp.Revision != record.ServerRevision || stamp.SnapshotJSON == "" || record.ConceptHash == nil || stamp.SemanticHash != *record.ConceptHash {
			continue
		}
		candidate := currentSnapshot{Kind: "legacy-snapshot-v1", GatewayID: record.ID, Project: project, SourceID: stamp.LegacyID, SnapshotJSON: stamp.SnapshotJSON, SemanticHash: stamp.SemanticHash, SemanticRevision: stamp.SourceRevision}
		if found && candidate != state {
			return currentSnapshot{}, nil, true, ErrDocumentUpdateNeedsOKF
		}
		state, found = candidate, true
	}
	if !found {
		return currentSnapshot{}, nil, false, nil
	}
	snapshot, err := verifiedCurrentSnapshot(record, project, state)
	return state, snapshot, true, err
}
