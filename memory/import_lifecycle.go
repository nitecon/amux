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
