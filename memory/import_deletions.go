package memory

import (
	"fmt"
	"reflect"
	"strings"
)

// rejectLegacyDeletionAmbiguity prevents a retained audit row from becoming a
// new live gateway record while its source identity is deleted or pending.
// Historical tombstones with no current source row do not affect this plan.
func rejectLegacyDeletionAmbiguity(source *LegacyMemorySource) error {
	for _, spec := range []struct {
		table string
		id    string
	}{
		{"memory_gateway_sync", "local_memory_id"},
		{"memory_gateway_delete_queue", "local_memory_id"},
		{"memory_concept_tombstones", "memory_id"},
	} {
		table := source.Metadata[spec.table]
		if len(table.Rows) == 0 {
			continue
		}
		columns := make(map[string]int, len(table.Columns))
		for i, name := range table.Columns {
			columns[name] = i
		}
		idIndex, ok := columns[spec.id]
		if !ok {
			return fmt.Errorf("legacy %s lacks source identity", spec.table)
		}
		for _, row := range table.Rows {
			if idIndex >= len(row) {
				return fmt.Errorf("invalid legacy %s row", spec.table)
			}
			id, ok := row[idIndex].(string)
			if !ok {
				continue
			}
			current, present := source.Memories[id]
			if !present {
				continue
			}
			projectIndex, ok := columns["project"]
			if !ok || projectIndex >= len(row) {
				return fmt.Errorf("legacy %s lacks project for current memory %s", spec.table, id)
			}
			project, exists := current.Fields["project"]
			if spec.table != "memory_concept_tombstones" {
				linkedProject, valid := row[projectIndex].(string)
				if !valid || strings.TrimSpace(linkedProject) == "" {
					return fmt.Errorf("invalid legacy %s project for current memory %s", spec.table, id)
				}
			}
			if !exists || (project != nil && !isLegacyProjectString(project)) || !reflect.DeepEqual(project, row[projectIndex]) {
				return fmt.Errorf("legacy %s project conflicts with current memory %s", spec.table, id)
			}
			switch spec.table {
			case "memory_gateway_sync":
				flagIndex, hasFlag := columns["tombstone_deleted"]
				if !hasFlag || flagIndex >= len(row) {
					return fmt.Errorf("legacy sync state missing for current memory %s", id)
				}
				flag, validFlag := row[flagIndex].(int64)
				if !validFlag || (flag != 0 && flag != 1) {
					return fmt.Errorf("invalid legacy sync state for current memory %s", id)
				}
				if flag == 1 {
					return fmt.Errorf("current memory %s has a deleted or pending gateway identity", id)
				}
			case "memory_gateway_delete_queue":
				return fmt.Errorf("current memory %s has a pending gateway deletion", id)
			case "memory_concept_tombstones":
				scopeIndex, ok := columns["scope"]
				if !ok || scopeIndex >= len(row) {
					return fmt.Errorf("legacy concept tombstone scope missing for current memory %s", id)
				}
				expected := "project"
				if project == nil {
					expected = "unscoped"
				} else if project == GlobalScopeIdent {
					expected = "global"
				}
				scope, valid := row[scopeIndex].(string)
				if !valid || scope != expected {
					return fmt.Errorf("legacy concept tombstone scope conflicts with current memory %s", id)
				}
				return fmt.Errorf("current memory %s has a legacy concept tombstone", id)
			}
		}
	}
	return nil
}

func isLegacyProjectString(value any) bool {
	_, ok := value.(string)
	return ok
}
