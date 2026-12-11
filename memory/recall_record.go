package memory

import (
	"encoding/json"

	"github.com/nitecon/amux/storage"
)

// RecallRecord removes recognized internal import and current-snapshot receipts
// from an agent-facing copy while retaining the canonical record and user data.
func RecallRecord(record storage.GatewayMemory) storage.GatewayMemory {
	var fields map[string]json.RawMessage
	if json.Unmarshal(gatewayMemoryProvenance(record.Provenance), &fields) != nil || fields == nil {
		return record
	}
	changed := false
	for _, candidate := range []struct{ key, kind string }{
		{importProvenanceKey, "agent-memory-import-v1"},
		{currentSnapshotKey, "legacy-snapshot-v1"},
	} {
		var marker struct {
			Kind string `json:"kind"`
		}
		if raw, exists := fields[candidate.key]; exists && json.Unmarshal(raw, &marker) == nil && marker.Kind == candidate.kind {
			delete(fields, candidate.key)
			changed = true
		}
	}
	if !changed {
		return record
	}
	if raw, err := json.Marshal(fields); err == nil {
		record.Provenance = json.RawMessage(raw)
	}
	return record
}
