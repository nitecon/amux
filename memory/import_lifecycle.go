package memory

import (
	"encoding/json"
	"fmt"

	"github.com/nitecon/amux/storage"
)

// Supersession is part of the legacy snapshot, outside its OKF document. A
// source stamp applies only to the canonical revision it was verified against.
func importedSuperseded(record storage.GatewayMemory) (bool, error) {
	var root map[string]json.RawMessage
	if json.Unmarshal(gatewayMemoryProvenance(record.Provenance), &root) != nil {
		return false, nil // Ordinary opaque provenance is not an import receipt.
	}
	if raw, found := root[currentSnapshotKey]; found {
		var marker struct {
			Kind string `json:"kind"`
		}
		if json.Unmarshal(raw, &marker) == nil && marker.Kind == "legacy-snapshot-v1" {
			var current currentSnapshot
			if json.Unmarshal(raw, &current) != nil || current.GatewayID != record.ID || current.Project != record.ProjectIdent {
				return false, fmt.Errorf("current imported memory snapshot is invalid")
			}
			snapshot, err := verifiedCurrentSnapshot(record, record.ProjectIdent, current)
			if err != nil {
				return false, fmt.Errorf("current imported memory snapshot is invalid: %w", err)
			}
			return snapshotSuperseded(snapshot.Fields["superseded_by"])
		}
	}
	var state importProvenance
	if json.Unmarshal(root[importProvenanceKey], &state) != nil || state.Kind != "agent-memory-import-v1" {
		return false, nil
	}
	for _, source := range state.Sources {
		if source.Revision != record.ServerRevision {
			continue
		}
		if source.SnapshotJSON != "" && (record.ConceptHash == nil || *record.ConceptHash != source.SemanticHash) {
			continue
		}
		superseded, err := legacySuperseded(source.SnapshotJSON, source.SemanticHash, source.Metadata)
		if err != nil {
			return false, err
		}
		if superseded {
			return true, nil
		}
	}
	return false, nil
}

func snapshotSuperseded(raw json.RawMessage) (bool, error) {
	if len(raw) == 0 {
		return false, fmt.Errorf("current imported snapshot has no superseded_by field")
	}
	var value *string
	if err := json.Unmarshal(raw, &value); err != nil {
		return false, fmt.Errorf("invalid current superseded_by field")
	}
	return value != nil, nil
}

func legacySuperseded(snapshot, hash string, metadata json.RawMessage) (bool, error) {
	var fields map[string]json.RawMessage
	if snapshot != "" {
		parsed, err := ParseLegacySnapshot([]byte(snapshot), hash)
		if err != nil {
			return false, err
		}
		fields = parsed.Fields
	} else if err := json.Unmarshal(metadata, &fields); err != nil || fields == nil {
		return false, fmt.Errorf("legacy memory metadata must be an object")
	}
	raw, present := fields["superseded_by"]
	if !present {
		return false, nil
	}
	var value *string
	if err := json.Unmarshal(raw, &value); err != nil {
		return false, fmt.Errorf("invalid legacy memory superseded_by")
	}
	// The source uses SQL IS NULL: a present empty string is superseded too.
	return value != nil, nil
}
