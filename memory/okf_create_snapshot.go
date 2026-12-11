package memory

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"

	"github.com/nitecon/amux/storage"
)

// initialOKFSnapshot uses current canonical data and, for plain imported
// records, descriptive fields from unambiguous current source receipts.
func initialOKFSnapshot(record storage.GatewayMemory, project string, concept *semanticConcept, create bool) (*LegacySnapshot, error) {
	str := func(value string) json.RawMessage { return appendLegacyJSONString(nil, value) }
	null := json.RawMessage("null")
	scope := "project"
	if project == GlobalScopeIdent {
		scope = "global"
	}
	agent := null
	sourceFile := null
	if create {
		if generated, ok := concept.fields["generated"].(map[string]any); ok {
			if by, ok := generated["by"].(string); ok {
				agent = str(by)
			}
		}
	} else {
		metadata, err := currentPlainImportDescription(record)
		if err != nil {
			return nil, err
		}
		for _, name := range []string{"agent", "source_file"} {
			if raw, found := metadata[name]; found {
				var value *string
				if err := json.Unmarshal(raw, &value); err != nil {
					return nil, fmt.Errorf("invalid source import %s", name)
				}
				if name == "agent" {
					agent = raw
				} else {
					sourceFile = raw
				}
			}
		}
	}
	identity := map[string]json.RawMessage{"id": str(record.ID), "memory_type": str(record.MemoryType), "project": str(project), "scope": str(scope)}
	okf := map[string]json.RawMessage{"type": str("Agent Memory/" + record.MemoryType), "title": null, "description": null, "resource": null, "status": str("stable"), "stale_after": null, "generated_by": agent, "generated_at": null, "extensions": json.RawMessage("{}"), "x-agent-memory": appendLegacyOrderedObject(nil, identity, legacyAgentMemoryFieldOrder)}
	fields := map[string]json.RawMessage{"body": str(record.Content), "content_raw": null, "tags": null, "project": str(project), "agent": agent, "source_file": sourceFile, "memory_type": str(record.MemoryType), "superseded_by": null, "condenser_version": null, "okf": appendLegacyOrderedObject(nil, okf, legacyOKFFieldOrder), "sources": json.RawMessage("[]"), "verifications": json.RawMessage("[]"), "relationships": json.RawMessage("[]")}
	raw := appendLegacyOrderedObject(nil, fields, legacySnapshotFieldOrder)
	sum := sha256.Sum256(raw)
	return ParseLegacySnapshot(raw, fmt.Sprintf("%x", sum))
}

// applyStoreMetadata preserves descriptive store fields in the current source
// snapshot. These are not authenticated gateway agent identity fields.
func applyStoreMetadata(snapshot *LegacySnapshot, agent, sourceFile *string) (*LegacySnapshot, error) {
	fields := make(map[string]json.RawMessage, len(snapshot.Fields))
	for key, value := range snapshot.Fields {
		fields[key] = append(json.RawMessage(nil), value...)
	}
	if agent != nil {
		fields["agent"] = appendLegacyJSONString(nil, *agent)
		okf, err := legacyJSONObject(fields["okf"], "okf")
		if err != nil {
			return nil, err
		}
		okf["generated_by"] = appendLegacyJSONString(nil, *agent)
		fields["okf"] = appendLegacyOrderedObject(nil, okf, legacyOKFFieldOrder)
	}
	if sourceFile != nil {
		fields["source_file"] = appendLegacyJSONString(nil, *sourceFile)
	}
	raw := appendLegacyOrderedObject(nil, fields, legacySnapshotFieldOrder)
	sum := sha256.Sum256(raw)
	return ParseLegacySnapshot(raw, fmt.Sprintf("%x", sum))
}
