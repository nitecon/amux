package memory

import (
	"context"
	"fmt"
	"slices"
	"sort"

	"github.com/nitecon/amux/storage"
)

// CurrentFilter selects current records without recording an access.
// A zero limit returns all matching records.
type CurrentFilter struct {
	MemoryType string
	Tags       []string
	Limit      int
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
		if filter.MemoryType != "" && record.MemoryType != filter.MemoryType {
			continue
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
