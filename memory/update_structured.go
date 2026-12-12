package memory

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"slices"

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

// updateStructuredCurrent edits a document-backed record through its current
// source snapshot. A record whose snapshot is missing or no longer matches its
// stored fields gets a fresh snapshot built from those fields, so an update
// always leaves the content and its OKF document in agreement.
func updateStructuredCurrent(ctx context.Context, gateway RecordTransport, project string, record storage.GatewayMemory, content, memoryType *string, tags *[]string) (PushResult, error) {
	// Preserve current tag order when tags were omitted; snapshots sort tags.
	actualTags := record.Tags
	if tags != nil {
		actualTags = cleanGatewayMemoryTags(*tags)
		tags = &actualTags
	}
	root, state, snapshot := storedCurrentSnapshot(record, project)
	rebuilt := snapshot == nil
	if rebuilt {
		typeChanged := false
		if memoryType != nil {
			normalized, _ := normalizedGatewayMemoryType(*memoryType, project == GlobalScopeIdent)
			typeChanged = normalized != record.MemoryType
		}
		if (content == nil || *content == record.Content) && !typeChanged && (tags == nil || slices.Equal(*tags, record.Tags)) {
			id, revision, hash := record.ID, record.ServerRevision, record.ContentHash
			return PushResult{Action: "unchanged", GatewayMemoryID: &id, ServerRevision: &revision, ContentHash: &hash}, nil
		}
		var err error
		root, state, snapshot, err = rebuiltCurrentProvenance(ctx, gateway, project, record, root)
		if err != nil {
			return PushResult{}, err
		}
		// The stored fields are what callers read and search, so they win over
		// a stored document that disagrees with them. The rebuilt snapshot
		// already carries the stored type.
		if content == nil {
			content = &record.Content
		}
		if tags == nil {
			tags = &record.Tags
		}
	}
	updated, changed, err := UpdateLegacySnapshot(snapshot, content, memoryType, tags)
	if err != nil {
		return PushResult{}, err
	}
	if !changed && !rebuilt {
		id, revision, hash := record.ID, record.ServerRevision, record.ContentHash
		return PushResult{Action: "unchanged", GatewayMemoryID: &id, ServerRevision: &revision, ContentHash: &hash}, nil
	}
	if state.SemanticRevision == math.MaxInt64 {
		return PushResult{}, fmt.Errorf("semantic revision overflow")
	}
	state.SemanticRevision++
	state.SnapshotJSON = string(updated.Raw)
	sum := sha256.Sum256(updated.Raw)
	state.SemanticHash = fmt.Sprintf("%x", sum)
	envelope, err := LegacySnapshotEnvelope(updated, state.SemanticRevision)
	if err != nil {
		return PushResult{}, err
	}
	envelope, err = ProjectLegacyOKFEnvelope(envelope, project)
	if err != nil {
		return PushResult{}, err
	}
	if err := validateGatewayMemoryOKF(PushItem{OKF: envelope, ConceptHash: &state.SemanticHash}); err != nil {
		return PushResult{}, err
	}
	currentRaw, err := json.Marshal(state)
	if err != nil {
		return PushResult{}, err
	}
	root[currentSnapshotKey] = currentRaw
	provenance, err := json.Marshal(root)
	if err != nil {
		return PushResult{}, err
	}
	if len(provenance) > OKFMaxEnvelopeBytes {
		return PushResult{}, fmt.Errorf("structured memory provenance exceeds byte limit")
	}
	var body, typ string
	var snapshotTags []string
	if json.Unmarshal(updated.Fields["body"], &body) != nil || json.Unmarshal(updated.Fields["memory_type"], &typ) != nil || json.Unmarshal(updated.Fields["tags"], &snapshotTags) != nil {
		return PushResult{}, fmt.Errorf("updated snapshot fields are invalid")
	}
	base := record.ServerRevision
	item := PushItem{GatewayMemoryID: &record.ID, BaseRevision: &base, ProjectIdent: &project, Content: &body, MemoryType: &typ, Tags: &actualTags, ConceptHash: &state.SemanticHash, OKF: envelope, Provenance: provenance, ClientCreatedAt: record.ClientCreatedAt, ClientUpdatedAt: record.ClientUpdatedAt}
	return pushCurrent(ctx, gateway, project, recordPushSource(record), item)
}

// storedCurrentSnapshot reads the record's provenance object and the current
// snapshot it holds. The snapshot is nil when none can be verified; root is nil
// when the provenance is not a JSON object.
func storedCurrentSnapshot(record storage.GatewayMemory, project string) (map[string]json.RawMessage, currentSnapshot, *LegacySnapshot) {
	var root map[string]json.RawMessage
	if json.Unmarshal(gatewayMemoryProvenance(record.Provenance), &root) != nil || root == nil {
		return nil, currentSnapshot{}, nil
	}
	if found, verified, handled, err := currentSnapshotFromProvenance(record, project, root); err == nil && handled {
		return root, found, verified
	}
	return root, currentSnapshot{}, nil
}

// rebuiltCurrentProvenance rebuilds the current snapshot for a record without a
// verified one. Provenance that is not a JSON object is kept whole under
// _amux_prior_provenance in the returned root.
func rebuiltCurrentProvenance(ctx context.Context, gateway RecordTransport, project string, record storage.GatewayMemory, root map[string]json.RawMessage) (map[string]json.RawMessage, currentSnapshot, *LegacySnapshot, error) {
	state, snapshot, err := rebuiltCurrentSnapshot(ctx, gateway, project, record)
	if err != nil {
		return nil, currentSnapshot{}, nil, err
	}
	if root == nil {
		root = map[string]json.RawMessage{}
		if stored := gatewayMemoryProvenance(record.Provenance); len(stored) != 0 {
			root["_amux_prior_provenance"] = stored
		}
	}
	return root, state, snapshot, nil
}

// rebuiltCurrentSnapshot starts a current source snapshot for a document-backed
// record that has none it can trust. A stored document is carried over whole:
// its type, descriptive metadata, sources and relationships. When it cannot
// be, the update stops before writing instead of dropping part of it.
func rebuiltCurrentSnapshot(ctx context.Context, gateway RecordTransport, project string, record storage.GatewayMemory) (currentSnapshot, *LegacySnapshot, error) {
	snapshot, err := initialOKFSnapshot(record, project, nil, false)
	if err != nil {
		return currentSnapshot{}, nil, err
	}
	state := currentSnapshot{Kind: "legacy-snapshot-v1", GatewayID: record.ID, Project: project, SourceID: record.ID}
	var envelope struct {
		Document string `json:"document"`
		Revision int64  `json:"revision"`
	}
	// Only a record with no stored document starts from its fields alone.
	if len(record.OKF) == 0 {
		return state, snapshot, nil
	}
	if err := json.Unmarshal(record.OKF, &envelope); err != nil {
		return currentSnapshot{}, nil, unconvertibleDocumentError(fmt.Errorf("unreadable OKF envelope: %w", err))
	}
	if envelope.Revision < 1 {
		return currentSnapshot{}, nil, unconvertibleDocumentError(fmt.Errorf("OKF envelope has no positive revision"))
	}
	state.SemanticRevision = envelope.Revision
	concept, err := semanticParseConcept(envelope.Document)
	if err != nil {
		return currentSnapshot{}, nil, unconvertibleDocumentError(err)
	}
	// The stored type is what callers read, so it wins over the document's.
	metadata, _ := concept.fields["x-agent-memory"].(map[string]any)
	if metadata == nil {
		metadata = map[string]any{}
		concept.fields["x-agent-memory"] = metadata
	}
	metadata["memory_type"] = record.MemoryType
	records, err := CurrentRecords(ctx, gateway, project)
	if err != nil {
		return currentSnapshot{}, nil, err
	}
	// Projection keeps relationships from other producers only when the
	// snapshot already holds them, so seed them from the document.
	curated, err := curatedDocumentEdges(metadata)
	if err != nil {
		return currentSnapshot{}, nil, unconvertibleDocumentError(err)
	}
	fields := make(map[string]json.RawMessage, len(snapshot.Fields))
	for key, value := range snapshot.Fields {
		fields[key] = value
	}
	fields["relationships"] = curated
	snapshot, err = projectOKFPut(&LegacySnapshot{Fields: fields}, concept, records, project)
	if err != nil {
		return currentSnapshot{}, nil, unconvertibleDocumentError(err)
	}
	return state, snapshot, nil
}

// curatedDocumentEdges returns snapshot relationship rows for the edges a
// document declares on behalf of a producer other than the document itself.
// The document carries no resolved target or ordinal for them.
func curatedDocumentEdges(metadata map[string]any) (json.RawMessage, error) {
	declared, _ := metadata["edges"].([]any)
	rows := []json.RawMessage{}
	for _, value := range declared {
		edge, _ := value.(map[string]any)
		producer, _ := edge["x-agent-memory-producer"].(string)
		switch producer {
		case "", "okf-document", "okf-markdown", "okf-sources":
			// Projection derives these from the document.
			continue
		}
		confidence, ok := edge["confidence"].(string)
		if !ok {
			confidence = "asserted"
		}
		row, err := putOrdered(map[string]any{"dst_memory_id": nil, "dst_ref": edge["target"], "relation": edge["relation"], "confidence": confidence, "producer": producer, "ordinal": nil,
			"metadata": putExtras(edge, "target", "relation", "confidence", "x-agent-memory-producer")},
			[]string{"dst_memory_id", "dst_ref", "relation", "confidence", "producer", "ordinal", "metadata"})
		if err != nil {
			return nil, err
		}
		rows = append(rows, row)
	}
	return putRawArray(rows), nil
}

func unconvertibleDocumentError(err error) error {
	return fmt.Errorf("the stored OKF document of this memory cannot be carried into an update (%v); read it with memory okf get, then replace the record using memory forget and memory okf put", err)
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
