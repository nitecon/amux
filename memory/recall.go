package memory

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"

	"github.com/nitecon/amux/storage"
)

// CurrentFilter selects current records without recording an access.
// A zero limit returns all matching records.
type CurrentFilter struct {
	MemoryType string
	// Agent matches the gateway agent that last wrote the record (its source
	// agent ID, or "user" for a human caller) or its descriptive agent.
	Agent *string
	Tags  []string
	Limit int
}

// FilterCurrentRecords reads one explicitly selected scope and orders matches
// by most recently updated, with IDs as a deterministic tie breaker.
func FilterCurrentRecords(ctx context.Context, gateway RecordTransport, project string, filter CurrentFilter) ([]storage.GatewayMemory, error) {
	if filter.Limit < 0 {
		return nil, fmt.Errorf("memory limit must not be negative")
	}
	filter.Tags = cleanGatewayMemoryTags(filter.Tags)
	records, err := CurrentRecords(ctx, gateway, project)
	if err != nil {
		return nil, err
	}
	matched := make([]storage.GatewayMemory, 0, len(records))
	for _, record := range records {
		hidden, err := importedSuperseded(record)
		if err != nil {
			return nil, err
		}
		if hidden {
			continue
		}
		if filter.MemoryType != "" && record.MemoryType != filter.MemoryType {
			continue
		}
		if filter.Agent != nil {
			agent, err := currentDescriptiveAgent(record)
			if err != nil {
				return nil, err
			}
			writer := record.SourceAgentID
			if (agent == nil || *agent != *filter.Agent) && (writer == nil || *writer != *filter.Agent) {
				continue
			}
		}
		include := true
		for _, tag := range filter.Tags {
			if !slices.Contains(record.Tags, tag) {
				include = false
				break
			}
		}
		if include {
			matched = append(matched, record)
		}
	}
	sort.Slice(matched, func(i, j int) bool {
		if matched[i].UpdatedAt != matched[j].UpdatedAt {
			return matched[i].UpdatedAt > matched[j].UpdatedAt
		}
		return matched[i].ID < matched[j].ID
	})
	if filter.Limit > 0 && len(matched) > filter.Limit {
		matched = matched[:filter.Limit]
	}
	return matched, nil
}

// The descriptive agent belongs to the current memory snapshot, independently
// of SourceAgentID, which identifies an authenticated execution instance.
func currentDescriptiveAgent(record storage.GatewayMemory) (*string, error) {
	var root map[string]json.RawMessage
	if json.Unmarshal(gatewayMemoryProvenance(record.Provenance), &root) != nil || root == nil {
		return nil, nil
	}
	_, snapshot, handled, err := currentSnapshotFromProvenance(record, record.ProjectIdent, root)
	if err != nil {
		return nil, err
	}
	if handled && snapshot != nil {
		return legacyOptionalString(snapshot.Fields["agent"], "agent")
	}
	var imported importProvenance
	if json.Unmarshal(root[importProvenanceKey], &imported) != nil || imported.Kind != "agent-memory-import-v1" {
		return nil, nil
	}
	var agent *string
	found := false
	for _, stamp := range imported.Sources {
		if stamp.Revision != record.ServerRevision || stamp.SnapshotJSON != "" {
			continue
		}
		fields, err := legacyJSONObject(stamp.Metadata, "import metadata")
		if err != nil {
			return nil, err
		}
		if _, exists := fields["agent"]; !exists {
			continue
		}
		value, err := legacyOptionalString(fields["agent"], "agent")
		if err != nil {
			return nil, err
		}
		if found && ((agent == nil) != (value == nil) || (agent != nil && value != nil && *agent != *value)) {
			return nil, fmt.Errorf("current memory has conflicting descriptive agents")
		}
		agent, found = value, true
	}
	return agent, nil
}
