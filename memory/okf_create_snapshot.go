package memory

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"

	"github.com/nitecon/amux/storage"
)

// initialOKFSnapshot supplies only current canonical data as the projection
// base; source import receipts are not treated as current semantic state.
func initialOKFSnapshot(record storage.GatewayMemory, project string, concept *semanticConcept, create bool) (*LegacySnapshot, error) {
	str := func(value string) json.RawMessage { return appendLegacyJSONString(nil, value) }
	null := json.RawMessage("null")
	scope := "project"
	if project == GlobalScopeIdent {
		scope = "global"
	}
	agent := null
	if create {
		if generated, ok := concept.fields["generated"].(map[string]any); ok {
			if by, ok := generated["by"].(string); ok {
				agent = str(by)
			}
		}
	}
	identity := map[string]json.RawMessage{"id": str(record.ID), "memory_type": str(record.MemoryType), "project": str(project), "scope": str(scope)}
	okf := map[string]json.RawMessage{"type": str("Agent Memory/" + record.MemoryType), "title": null, "description": null, "resource": null, "status": str("stable"), "stale_after": null, "generated_by": agent, "generated_at": null, "extensions": json.RawMessage("{}"), "x-agent-memory": appendLegacyOrderedObject(nil, identity, legacyAgentMemoryFieldOrder)}
	fields := map[string]json.RawMessage{"body": str(record.Content), "content_raw": null, "tags": null, "project": str(project), "agent": agent, "source_file": null, "memory_type": str(record.MemoryType), "superseded_by": null, "condenser_version": null, "okf": appendLegacyOrderedObject(nil, okf, legacyOKFFieldOrder), "sources": json.RawMessage("[]"), "verifications": json.RawMessage("[]"), "relationships": json.RawMessage("[]")}
	raw := appendLegacyOrderedObject(nil, fields, legacySnapshotFieldOrder)
	sum := sha256.Sum256(raw)
	return ParseLegacySnapshot(raw, fmt.Sprintf("%x", sum))
}
