package memory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"

	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
)

type ImportCurrentRequest struct {
	SourceNamespace string              `json:"source_namespace"`
	SourceSHA256    string              `json:"source_sha256"`
	Memories        []ImportCurrentItem `json:"memories"`
	// Source is the authenticated caller recorded on records this import
	// creates. The gateway handler sets it; it is never read from the wire.
	Source PushSource `json:"-"`
}

type ImportCurrentItem struct {
	LegacyID       string          `json:"legacy_id"`
	GatewayID      *string         `json:"gateway_id,omitempty"`
	BaseRevision   *int64          `json:"base_revision,omitempty"`
	Content        string          `json:"content"`
	MemoryType     string          `json:"memory_type"`
	Tags           []string        `json:"tags"`
	CreatedAt      *int64          `json:"created_at"`
	UpdatedAt      *int64          `json:"updated_at"`
	SourceMetadata json.RawMessage `json:"source_metadata"`
	SnapshotJSON   string          `json:"snapshot_json"`
	SemanticHash   string          `json:"semantic_hash"`
	SourceRevision int64           `json:"source_revision"`
	AccessCount    *int64          `json:"access_count"`
}

type ImportCurrentResult struct {
	LegacyID       string  `json:"legacy_id"`
	Action         string  `json:"action"`
	GatewayID      *string `json:"gateway_id,omitempty"`
	ServerRevision *int64  `json:"server_revision,omitempty"`
	Error          string  `json:"error,omitempty"`
}

type ImportCurrentResponse struct {
	ProjectIdent   string                `json:"project_ident"`
	ServerRevision int64                 `json:"server_revision"`
	Results        []ImportCurrentResult `json:"results"`
}

type importStamp struct {
	SourceSHA256   string          `json:"source_sha256"`
	LegacyID       string          `json:"legacy_id"`
	SnapshotJSON   string          `json:"snapshot_json"`
	SemanticHash   string          `json:"semantic_hash"`
	SourceRevision int64           `json:"source_revision"`
	Metadata       json.RawMessage `json:"metadata"`
	CreatedAt      *int64          `json:"created_at"`
	UpdatedAt      *int64          `json:"updated_at"`
	AccessCount    *int64          `json:"access_count"`
	Revision       int64           `json:"gateway_revision"`
	MappedBase     *int64          `json:"mapped_base"`
}

type importProvenance struct {
	Kind    string                 `json:"kind"`
	Sources map[string]importStamp `json:"sources"`
}

const importProvenanceKey = "_amux_legacy_import"

var ErrImportRequest = errors.New("invalid memory import request")

// ImportCurrent imports complete current snapshots. It never merges by content
// or overwrites a changed destination, and records each source contribution once.
func ImportCurrent(ctx context.Context, store *storage.Store, project string, request ImportCurrentRequest) (*ImportCurrentResponse, error) {
	project = projectid.NormalizeIdent(project)
	if strings.TrimSpace(request.SourceNamespace) != request.SourceNamespace || request.SourceNamespace == "" || len(request.SourceNamespace) > 256 || !validMemoryHash(request.SourceSHA256) || len(request.Memories) > PushBatchLimit {
		return nil, ErrImportRequest
	}
	response := &ImportCurrentResponse{ProjectIdent: project, Results: make([]ImportCurrentResult, 0, len(request.Memories))}
	err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		if project == GlobalScopeIdent {
			if err := tx.InsertProjectIfMissing(ctx, storage.Project{Ident: project, ChannelName: project, RoomID: project, Kind: "adhoc", CreatedAt: gatewayMemoryNow()}); err != nil {
				return err
			}
		} else if found, err := tx.ProjectExists(ctx, project); err != nil {
			return err
		} else if !found {
			return fmt.Errorf("memory import project not found")
		}
		for _, item := range request.Memories {
			result, err := importCurrentItem(ctx, tx, project, request, item)
			if err != nil {
				return err
			}
			response.Results = append(response.Results, result)
		}
		var err error
		response.ServerRevision, err = tx.Revision(ctx, project)
		return err
	})
	if err != nil {
		return nil, err
	}
	return response, nil
}

func importCurrentItem(ctx context.Context, tx *storage.GatewayMemoryTx, project string, request ImportCurrentRequest, item ImportCurrentItem) (ImportCurrentResult, error) {
	result := ImportCurrentResult{LegacyID: item.LegacyID}
	reject := func(action, message string) (ImportCurrentResult, error) {
		result.Action, result.Error = action, message
		return result, nil
	}
	if ValidateRecordID(item.LegacyID) != nil || (item.AccessCount != nil && *item.AccessCount < 0) || len(item.SnapshotJSON) > OKFMaxEnvelopeBytes || len(item.SourceMetadata) == 0 || len(item.SourceMetadata) > OKFMaxEnvelopeBytes || !json.Valid(item.SourceMetadata) {
		return reject("rejected", "invalid source identity, metadata or access count")
	}
	if !importMetadataAccessMatches(item.SourceMetadata, item.AccessCount) {
		return reject("rejected", "source metadata does not match its access contribution")
	}
	if item.GatewayID != nil && (ValidateRecordID(*item.GatewayID) != nil || item.BaseRevision == nil || *item.BaseRevision < 1) {
		return reject("rejected", "explicit gateway mapping requires a canonical ID and base revision")
	}
	plain := item.SnapshotJSON == "" && item.SemanticHash == "" && item.SourceRevision == 0
	var envelope json.RawMessage
	var snapshot *LegacySnapshot
	var err error
	if !plain {
		if item.SourceRevision < 1 {
			return reject("rejected", "invalid source revision")
		}
		snapshot, err = ParseLegacySnapshot([]byte(item.SnapshotJSON), item.SemanticHash)
		if err != nil {
			return reject("rejected", "invalid source snapshot")
		}
		envelope, err = LegacySnapshotEnvelope(snapshot, item.SourceRevision)
		if err != nil {
			return reject("rejected", "source snapshot cannot be represented as OKF")
		}
		envelope, err = ProjectLegacyOKFEnvelope(envelope, project)
		if err != nil {
			return reject("rejected", "source snapshot cannot be mapped to the destination scope")
		}
		if err := validateGatewayMemoryOKF(PushItem{OKF: envelope, ConceptHash: &item.SemanticHash}); err != nil {
			return reject("rejected", "source OKF exceeds gateway limits")
		}
	}
	superseded, err := legacySuperseded(item.SnapshotJSON, item.SemanticHash, item.SourceMetadata)
	if err != nil {
		return reject("rejected", "invalid source lifecycle metadata")
	}
	var source struct {
		Body       string   `json:"body"`
		MemoryType string   `json:"memory_type"`
		Tags       []string `json:"tags"`
		OKF        struct {
			AgentMemory struct {
				ID string `json:"id"`
			} `json:"x-agent-memory"`
		} `json:"okf"`
	}
	if !plain && (json.Unmarshal(snapshot.Raw, &source) != nil || source.OKF.AgentMemory.ID != item.LegacyID || source.Body != item.Content) {
		return reject("rejected", "snapshot does not match source identity or content")
	}
	typ, err := normalizedGatewayMemoryType(item.MemoryType, project == GlobalScopeIdent)
	if err != nil {
		return reject("rejected", err.Error())
	}
	if !plain {
		sourceType, err := normalizedGatewayMemoryType(source.MemoryType, project == GlobalScopeIdent)
		if err != nil || sourceType != typ || !equalImportTags(source.Tags, item.Tags) {
			return reject("rejected", "snapshot does not match source type or tags")
		}
	}
	if err := validateImportMetadata(item, snapshot, typ, project == GlobalScopeIdent); err != nil {
		return reject("rejected", "source metadata does not match current record")
	}
	clientID := "legacy-import:" + request.SourceNamespace
	linked, err := tx.LinkedMemoryID(ctx, project, clientID, item.LegacyID)
	if err != nil {
		return result, err
	}
	if linked != "" && item.GatewayID != nil && linked != *item.GatewayID {
		return reject("conflict", "source is linked to a different gateway record")
	}
	id := linked
	if id == "" && item.GatewayID != nil {
		id = *item.GatewayID
	}
	if id == "" {
		id = item.LegacyID
	}
	record, exists, err := tx.MemoryByID(ctx, id)
	if err != nil {
		return result, err
	}
	if exists && (record.ProjectIdent != project || record.TombstonedAt != nil) {
		return reject("conflict", "gateway ID belongs to another or deleted record")
	}
	if !exists && (linked != "" || item.GatewayID != nil) {
		return reject("conflict", "mapped gateway record is missing")
	}
	if exists && linked == "" && item.GatewayID == nil {
		return reject("conflict", "legacy ID is already in use")
	}
	var provenance importProvenance
	root := map[string]json.RawMessage{}
	if exists {
		if linked == "" && (!reflect.DeepEqual(item.CreatedAt, record.ClientCreatedAt) || !reflect.DeepEqual(item.UpdatedAt, record.ClientUpdatedAt)) {
			return reject("conflict", "gateway metadata cannot be verified against source")
		}
		if record.Content != item.Content || record.MemoryType != typ || !reflect.DeepEqual(record.Tags, cleanGatewayMemoryTags(item.Tags)) {
			return reject("conflict", "gateway record differs from source")
		}
		raw, err := json.Marshal(record.Provenance)
		if err != nil {
			return result, err
		}
		if !bytes.Equal(bytes.TrimSpace(raw), []byte("null")) && (json.Unmarshal(raw, &root) != nil || root == nil) {
			return reject("conflict", "existing provenance is not an object")
		}
	} else {
		revision, err := nextGatewayMemoryRevision(ctx, tx, project)
		if err != nil {
			return result, err
		}
		now := gatewayMemoryNow()
		record = storage.GatewayMemory{ID: id, ProjectIdent: project, ServerRevision: revision, Content: item.Content, MemoryType: typ, Tags: cleanGatewayMemoryTags(item.Tags), ContentHash: memoryHash(item.Content), SourceAgentID: request.Source.AgentID, SourceHostname: request.Source.Hostname, ClientCreatedAt: item.CreatedAt, ClientUpdatedAt: item.UpdatedAt, CreatedAt: now, UpdatedAt: now}
	}
	if raw, ok := root[importProvenanceKey]; ok {
		if json.Unmarshal(raw, &provenance) != nil || provenance.Kind != "agent-memory-import-v1" || provenance.Sources == nil {
			return reject("conflict", "import provenance key is incompatible")
		}
	} else if linked != "" {
		return reject("conflict", "source provenance is missing")
	} else {
		provenance = importProvenance{Kind: "agent-memory-import-v1", Sources: map[string]importStamp{}}
	}
	key := request.SourceNamespace + ":" + item.LegacyID
	for _, stamp := range provenance.Sources {
		if stamp.LegacyID != item.LegacyID {
			return reject("conflict", "distinct source identities cannot share a gateway record")
		}
	}
	previous, found := provenance.Sources[key]
	if linked != "" && !found {
		return reject("conflict", "source provenance is missing")
	}
	if item.BaseRevision != nil && *item.BaseRevision != record.ServerRevision && !(found && previous.Revision == record.ServerRevision && previous.MappedBase != nil && *item.BaseRevision == *previous.MappedBase) {
		return reject("conflict", "gateway revision changed")
	}
	if found && (previous.Revision != record.ServerRevision || previous.LegacyID != item.LegacyID || previous.SemanticHash != item.SemanticHash || previous.SourceRevision != item.SourceRevision || previous.SnapshotJSON != item.SnapshotJSON || !sameImportMetadata(previous.Metadata, item.SourceMetadata) || !reflect.DeepEqual(previous.CreatedAt, item.CreatedAt) || !reflect.DeepEqual(previous.UpdatedAt, item.UpdatedAt) || (previous.AccessCount != nil && (item.AccessCount == nil || *item.AccessCount < *previous.AccessCount))) {
		return reject("conflict", "source or gateway state changed")
	}
	if exists && plain && (len(record.OKF) != 0 || record.ConceptHash != nil) {
		return reject("conflict", "plain source cannot replace structured gateway metadata")
	}
	if exists && !plain && len(record.OKF) != 0 && (record.ConceptHash == nil || *record.ConceptHash != item.SemanticHash || !memoryOKFMatches(PushItem{OKF: envelope}, record)) {
		return reject("conflict", "gateway OKF differs from source")
	}
	currentSuperseded, err := importedSuperseded(record)
	if err != nil {
		return reject("conflict", "gateway lifecycle metadata is invalid")
	}
	if exists && len(provenance.Sources) != 0 && currentSuperseded != superseded {
		return reject("conflict", "source lifecycle differs from the imported gateway record")
	}
	metadataChanged := exists && ((!plain && len(record.OKF) == 0) || currentSuperseded != superseded)
	if metadataChanged {
		if !plain && len(record.OKF) == 0 && record.ConceptHash != nil {
			return reject("conflict", "gateway OKF metadata is incomplete")
		}
		revision, err := nextGatewayMemoryRevision(ctx, tx, project)
		if err != nil {
			return result, err
		}
		record.ServerRevision = revision
		record.UpdatedAt = gatewayMemoryNow()
		encoded, err := json.Marshal(root)
		if err != nil {
			return result, err
		}
		cleaned, err := scrubStaleImportBodies(encoded, record.ServerRevision, false)
		if err != nil {
			return result, err
		}
		if err := json.Unmarshal(cleaned, &root); err != nil {
			return result, err
		}
		if raw, ok := root[importProvenanceKey]; ok {
			if err := json.Unmarshal(raw, &provenance); err != nil {
				return result, err
			}
		}
	}
	if !plain && (!exists || len(record.OKF) == 0) {
		record.OKF = envelope
		record.ConceptHash = &item.SemanticHash
	}
	// A lifecycle-only change advances the canonical revision too. Keep all
	// existing source stamps attached to that same verified semantic state.
	if metadataChanged {
		for key, stamp := range provenance.Sources {
			stamp.Revision = record.ServerRevision
			provenance.Sources[key] = stamp
		}
	}
	delta := int64(0)
	if item.AccessCount != nil {
		delta = *item.AccessCount
	}
	if found && previous.AccessCount != nil {
		delta -= *previous.AccessCount
	}
	mappedBase := item.BaseRevision
	if found {
		mappedBase = previous.MappedBase
	}
	provenance.Sources[key] = importStamp{SourceSHA256: request.SourceSHA256, LegacyID: item.LegacyID, SnapshotJSON: item.SnapshotJSON, SemanticHash: item.SemanticHash, SourceRevision: item.SourceRevision, Metadata: item.SourceMetadata, CreatedAt: item.CreatedAt, UpdatedAt: item.UpdatedAt, AccessCount: item.AccessCount, Revision: record.ServerRevision, MappedBase: mappedBase}
	state, err := marshalImportProvenance(root[importProvenanceKey], provenance)
	if err != nil {
		return result, err
	}
	root[importProvenanceKey] = state
	raw, err := json.Marshal(root)
	if err != nil {
		return result, err
	}
	if len(raw) > OKFMaxEnvelopeBytes {
		return reject("rejected", "combined import provenance exceeds byte limit")
	}
	if metadataChanged {
		if err := tx.InvalidateMemorySearch(ctx, record.ID); err != nil {
			return result, err
		}
	}
	record.Provenance = json.RawMessage(raw)
	if exists {
		err = tx.UpdateMemory(ctx, record)
	} else {
		err = tx.InsertMemory(ctx, record)
	}
	if err != nil {
		return result, err
	}
	if err := tx.AddMemoryAccess(ctx, project, record.ID, delta); err != nil {
		return result, err
	}
	if err := tx.SaveLink(ctx, project, clientID, item.LegacyID, record.ID, gatewayMemoryNow()); err != nil {
		return result, err
	}
	action := "created"
	if exists && found {
		action = "unchanged"
	} else if exists {
		action = "mapped"
	}
	result.Action, result.GatewayID, result.ServerRevision = action, &record.ID, &record.ServerRevision
	return result, nil
}

func sameImportMetadata(a, b []byte) bool {
	x, err := decodeImportJSON(a)
	if err != nil {
		return false
	}
	y, err := decodeImportJSON(b)
	// Reads update this source counter without altering semantic state. Its
	// monotonic contribution is checked separately against the previous stamp.
	if fields, ok := x.(map[string]any); ok {
		delete(fields, "access_count")
	}
	if fields, ok := y.(map[string]any); ok {
		delete(fields, "access_count")
	}
	return err == nil && reflect.DeepEqual(x, y)
}

func importMetadataAccessMatches(raw json.RawMessage, count *int64) bool {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return false
	}
	value, present := fields["access_count"]
	if !present {
		return true
	}
	var sourceCount *int64
	if json.Unmarshal(value, &sourceCount) != nil {
		return false
	}
	return reflect.DeepEqual(sourceCount, count)
}
