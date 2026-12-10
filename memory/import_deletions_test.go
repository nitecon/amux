package memory

import (
	"strings"
	"testing"

	"github.com/nitecon/amux/storage"
)

func TestLegacyImportBlocksAmbiguousCurrentDeletion(t *testing.T) {
	id := "a36b4afa-be55-4436-8449-a9bb94df2372"
	project := "source-project"
	for _, tc := range []struct {
		name, table string
		columns     []string
		row         []any
	}{
		{"deleted sync", "memory_gateway_sync", []string{"local_memory_id", "project", "sync_state", "tombstone_deleted"}, []any{id, project, "tombstoned", int64(1)}},
		{"malformed sync", "memory_gateway_sync", []string{"local_memory_id", "project", "sync_state", "tombstone_deleted"}, []any{id, project, "linked", int64(2)}},
		{"queued deletion", "memory_gateway_delete_queue", []string{"local_memory_id", "project"}, []any{id, project}},
		{"concept tombstone", "memory_concept_tombstones", []string{"memory_id", "project", "scope"}, []any{id, project, "project"}},
		{"scope mismatch", "memory_concept_tombstones", []string{"memory_id", "project", "scope"}, []any{id, project, "global"}},
		{"project mismatch", "memory_gateway_sync", []string{"local_memory_id", "project", "sync_state", "tombstone_deleted"}, []any{id, "other", "linked", int64(0)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := &LegacyMemorySource{SHA256: strings.Repeat("a", 64), Memories: map[string]LegacyMemory{id: planFixture(id, project)}, Metadata: map[string]storage.SQLiteTable{tc.table: {Columns: tc.columns, Rows: [][]any{tc.row}}}}
			options := LegacyImportOptions{SourceNamespace: "fixture", Projects: []LegacyProjectMapping{{Source: &project, Destination: "alpha"}}}
			plan, err := PlanLegacyMemory(source, options)
			if err == nil || plan != nil {
				t.Fatalf("unsafe source planned: %+v %v", plan, err)
			}
		})
	}
}

func TestLegacyImportIgnoresHistoricalAbsentIDsAndAllowsActiveSync(t *testing.T) {
	id := "a36b4afa-be55-4436-8449-a9bb94df2372"
	old := "b36b4afa-be55-4436-8449-a9bb94df2372"
	for _, project := range []any{nil, GlobalScopeIdent, "source-project"} {
		var sourceProject *string
		if value, ok := project.(string); ok {
			sourceProject = &value
		}
		source := &LegacyMemorySource{SHA256: strings.Repeat("a", 64), Memories: map[string]LegacyMemory{id: planFixture(id, project)}, Metadata: map[string]storage.SQLiteTable{
			"memory_gateway_delete_queue": {Columns: []string{"local_memory_id", "project"}, Rows: [][]any{{old, "unrelated"}}},
			"memory_concept_tombstones":   {Columns: []string{"memory_id", "project", "scope"}, Rows: [][]any{{old, "unrelated", "project"}}},
		}}
		if project != nil {
			source.Metadata["memory_gateway_sync"] = storage.SQLiteTable{Columns: []string{"local_memory_id", "project", "sync_state", "tombstone_deleted"}, Rows: [][]any{{id, project, "linked", int64(0)}}}
		}
		options := LegacyImportOptions{SourceNamespace: "fixture", Projects: []LegacyProjectMapping{{Source: sourceProject, Destination: "alpha"}}}
		plan, err := PlanLegacyMemory(source, options)
		if err != nil || len(plan) != 1 || len(plan[0].Request.Memories) != 1 {
			t.Fatalf("project=%v plan=%+v err=%v", project, plan, err)
		}
	}
}

func TestLegacyImportBlocksMatchingNullableScope(t *testing.T) {
	id := "a36b4afa-be55-4436-8449-a9bb94df2372"
	for _, tc := range []struct {
		project any
		scope   string
	}{{nil, "unscoped"}, {GlobalScopeIdent, "global"}} {
		source := &LegacyMemorySource{Memories: map[string]LegacyMemory{id: planFixture(id, tc.project)}, Metadata: map[string]storage.SQLiteTable{"memory_concept_tombstones": {Columns: []string{"memory_id", "project", "scope"}, Rows: [][]any{{id, tc.project, tc.scope}}}}}
		if err := rejectLegacyDeletionAmbiguity(source); err == nil || !strings.Contains(err.Error(), "tombstone") {
			t.Fatalf("scope=%v error=%v", tc.project, err)
		}
	}
}

func TestLegacyImportExplicitExclusionsPreserveSourceAndDeletionGuards(t *testing.T) {
	live, deleted := "a36b4afa-be55-4436-8449-a9bb94df2372", "b36b4afa-be55-4436-8449-a9bb94df2372"
	project := "source-project"
	source := &LegacyMemorySource{SHA256: strings.Repeat("a", 64), Memories: map[string]LegacyMemory{
		live: planFixture(live, project), deleted: planFixture(deleted, project),
	}, Metadata: map[string]storage.SQLiteTable{
		"memory_gateway_delete_queue": {Columns: []string{"local_memory_id", "project"}, Rows: [][]any{{deleted, project}}},
	}}
	options := LegacyImportOptions{SourceNamespace: "fixture", Projects: []LegacyProjectMapping{{Source: &project, Destination: "alpha"}}, ExcludedIDs: []string{deleted}}
	for range 2 {
		plan, err := PlanLegacyMemory(source, options)
		if err != nil || len(plan) != 1 || len(plan[0].Request.Memories) != 1 || plan[0].Request.Memories[0].LegacyID != live {
			t.Fatalf("plan=%+v err=%v", plan, err)
		}
		preview := PreviewLegacyMemory(source, plan)
		if preview.Count != 1 || len(preview.ExcludedIDs) != 1 || preview.ExcludedIDs[0] != deleted {
			t.Fatalf("preview=%+v", preview)
		}
	}
	if len(source.Memories) != 2 || len(source.Metadata["memory_gateway_delete_queue"].Rows) != 1 {
		t.Fatal("planning mutated the frozen source")
	}
	options.ExcludedIDs = []string{live}
	if _, err := PlanLegacyMemory(source, options); err == nil {
		t.Fatal("excluding another record bypassed the deletion guard")
	}
	for _, excluded := range [][]string{{deleted, deleted}, {"not-an-id"}, {"c36b4afa-be55-4436-8449-a9bb94df2372"}} {
		options.ExcludedIDs = excluded
		if _, err := PlanLegacyMemory(source, options); err == nil {
			t.Fatal("accepted invalid exclusion")
		}
	}
	options.ExcludedIDs = []string{deleted}
	options.Records = map[string]LegacyGatewayMapping{deleted: {GatewayID: deleted, BaseRevision: 1}}
	if _, err := PlanLegacyMemory(source, options); err == nil {
		t.Fatal("accepted both exclusion and destination mapping")
	}
}
