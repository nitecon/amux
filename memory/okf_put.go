package memory

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"strings"
)

// OKFPutResult identifies the gateway record and its semantic revision. A
// preview validates the same source revision and projection without writing.
type OKFPutResult struct {
	GatewayMemoryID  string      `json:"gateway_memory_id,omitempty"`
	ServerRevision   int64       `json:"server_revision,omitempty"`
	Created          bool        `json:"created,omitempty"`
	SemanticRevision int64       `json:"semantic_revision"`
	Changed          bool        `json:"changed"`
	DryRun           bool        `json:"dry_run"`
	Result           *PushResult `json:"result,omitempty"`
}

// PutCurrentOKF replaces the complete document of a verified current snapshot.
// Relationship targets are resolved only against the authorized selected scope.
func PutCurrentOKF(ctx context.Context, gateway RecordTransport, project, id string, expectedSemanticRevision *int64, input io.Reader, dryRun bool) (*OKFPutResult, error) {
	return putCurrentOKF(ctx, gateway, project, id, expectedSemanticRevision, nil, input, dryRun)
}

func putCurrentOKF(ctx context.Context, gateway RecordTransport, project, id string, expectedSemanticRevision, expectedGatewayRevision *int64, input io.Reader, dryRun bool) (*OKFPutResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if input == nil {
		return nil, fmt.Errorf("OKF input is required")
	}
	data, err := io.ReadAll(io.LimitReader(input, okfCodecMaxDocumentBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > okfCodecMaxDocumentBytes {
		return nil, fmt.Errorf("OKF document exceeds byte limit")
	}
	concept, err := semanticParseConcept(string(data))
	if err != nil {
		return nil, err
	}
	record, err := CurrentRecord(ctx, gateway, project, id)
	if err != nil {
		return nil, err
	}
	if expectedGatewayRevision != nil && record.ServerRevision != *expectedGatewayRevision {
		return nil, ErrRecordConflict
	}
	var (
		root     map[string]json.RawMessage
		state    currentSnapshot
		snapshot *LegacySnapshot
	)
	stored := gatewayMemoryProvenance(record.Provenance)
	if json.Unmarshal(stored, &root) == nil && root != nil {
		if found, verified, handled, err := currentSnapshotFromProvenance(record, project, root); err == nil && handled {
			state, snapshot = found, verified
		}
	}
	// A document stored without a snapshot that can be verified, such as one
	// pushed by a sync client, gets one built from the stored record, exactly
	// as a field update does. The put then replaces the document and records
	// the snapshot in the same revision-checked write.
	rebuilt := snapshot == nil
	if rebuilt {
		state, snapshot, err = rebuiltCurrentSnapshot(ctx, gateway, project, record)
		if err != nil {
			return nil, err
		}
		if root == nil {
			root = map[string]json.RawMessage{}
			if len(stored) != 0 {
				root["_amux_prior_provenance"] = stored
			}
		}
	}
	if expectedSemanticRevision != nil && *expectedSemanticRevision != state.SemanticRevision {
		return nil, ErrRecordConflict
	}
	meta, _ := concept.fields["x-agent-memory"].(map[string]any)
	if meta != nil {
		if v, ok := meta["id"].(string); ok && v != state.SourceID {
			return nil, fmt.Errorf("document ID differs from current source identity")
		}
		if v, ok := meta["project"].(string); ok && v != project {
			return nil, fmt.Errorf("document project differs from selected scope")
		}
		scope := "project"
		if project == GlobalScopeIdent {
			scope = "global"
		}
		if v, ok := meta["scope"].(string); ok && v != scope {
			return nil, fmt.Errorf("document scope differs from selected scope")
		}
	}
	typ := "user"
	if v, ok := meta["memory_type"].(string); ok && v != "" {
		typ = v
	}
	normalized, err := normalizedGatewayMemoryType(typ, project == GlobalScopeIdent)
	if err != nil || normalized != typ {
		return nil, fmt.Errorf("invalid document memory type")
	}
	scope := "project"
	ident := project
	if project == GlobalScopeIdent {
		scope = "global"
		ident = ""
	}
	// A record rebuilt from its fields alone has no document revision yet.
	candidate, err := RenderNormalizedOKFDocument(string(data), OKFRenderContext{ID: state.SourceID, Revision: max(state.SemanticRevision, 1), MemoryType: typ, Scope: scope, ProjectIdent: ident})
	if err != nil {
		return nil, err
	}
	next, err := semanticParseConcept(candidate)
	if err != nil {
		return nil, err
	}
	// A rebuilt snapshot is always written, so the record gains its snapshot
	// even when the document itself is unchanged.
	sameDocument := false
	if !rebuilt {
		var oldEnvelope struct {
			Document string `json:"document"`
		}
		if err := json.Unmarshal(record.OKF, &oldEnvelope); err != nil {
			return nil, fmt.Errorf("stored OKF envelope is unreadable: %w", err)
		}
		old, err := semanticParseConcept(oldEnvelope.Document)
		if err != nil {
			return nil, err
		}
		oldHash, err := old.codecHash()
		if err != nil {
			return nil, err
		}
		newHash, err := next.codecHash()
		if err != nil {
			return nil, err
		}
		sameDocument = oldHash == newHash
	}
	result := &OKFPutResult{GatewayMemoryID: id, SemanticRevision: state.SemanticRevision, Changed: !sameDocument || !legacyJSONNull(snapshot.Fields["content_raw"]), DryRun: dryRun}
	if !result.Changed {
		return result, nil
	}
	if state.SemanticRevision == math.MaxInt64 {
		return nil, fmt.Errorf("semantic revision overflow")
	}
	var updated *LegacySnapshot
	if sameDocument {
		fields := make(map[string]json.RawMessage, len(snapshot.Fields))
		for key, value := range snapshot.Fields {
			fields[key] = value
		}
		fields["content_raw"] = json.RawMessage("null")
		raw := appendEnrichObject(fields, legacySnapshotFieldOrder)
		sum := sha256.Sum256(raw)
		updated, err = ParseLegacySnapshot(raw, fmt.Sprintf("%x", sum))
	} else {
		records, loadErr := CurrentRecords(ctx, gateway, project)
		if loadErr != nil {
			return nil, loadErr
		}
		updated, err = projectOKFPut(snapshot, next, records, project)
	}
	if err != nil {
		return nil, err
	}
	state.SemanticRevision++
	state.SnapshotJSON = string(updated.Raw)
	sum := sha256.Sum256(updated.Raw)
	state.SemanticHash = fmt.Sprintf("%x", sum)
	envelope, err := LegacySnapshotEnvelope(updated, state.SemanticRevision)
	if err != nil {
		return nil, err
	}
	envelope, err = ProjectLegacyOKFEnvelope(envelope, project)
	if err != nil {
		return nil, err
	}
	if err := validateGatewayMemoryOKF(PushItem{OKF: envelope, ConceptHash: &state.SemanticHash}); err != nil {
		return nil, err
	}
	stateRaw, err := json.Marshal(state)
	if err != nil {
		return nil, err
	}
	root[currentSnapshotKey] = stateRaw
	provenance, err := json.Marshal(root)
	if err != nil {
		return nil, err
	}
	if len(provenance) > OKFMaxEnvelopeBytes {
		return nil, fmt.Errorf("structured memory provenance exceeds byte limit")
	}
	if dryRun {
		return result, nil
	}
	body := next.fields["body"].(string)
	tagsAny := next.fields["tags"].([]any)
	tags := make([]string, 0, len(tagsAny))
	for _, tag := range tagsAny {
		tags = append(tags, tag.(string))
	}
	if sameDocument {
		body, typ, tags = record.Content, record.MemoryType, record.Tags
	}
	base := record.ServerRevision
	item := PushItem{GatewayMemoryID: &record.ID, BaseRevision: &base, ProjectIdent: &project, Content: &body, MemoryType: &typ, Tags: &tags, ConceptHash: &state.SemanticHash, OKF: envelope, Provenance: provenance, ClientCreatedAt: record.ClientCreatedAt, ClientUpdatedAt: record.ClientUpdatedAt}
	write, err := pushCurrent(ctx, gateway, project, recordPushSource(record), item)
	if err != nil {
		return nil, err
	}
	if write.Error != nil || write.Action != "updated" {
		return nil, fmt.Errorf("OKF write outcome uncertain: unexpected action %s", strings.TrimSpace(write.Action))
	}
	result.SemanticRevision = state.SemanticRevision
	result.Result = &write
	return result, nil
}
