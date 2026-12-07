package memory

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/nitecon/amux/storage"
)

// LegacyMemorySource is a verified export, not permission to write a destination
// or remove a source. Working context and derived search data are excluded.
type LegacyMemorySource struct {
	SHA256    string
	Memories  map[string]LegacyMemory
	Revisions []LegacyMemoryRevision
	Metadata  map[string]storage.SQLiteTable
}

type LegacyMemory struct {
	Fields          map[string]any
	CurrentRevision int64
	Snapshot        *LegacySnapshot
}

type LegacyMemoryRevision struct {
	MemoryID string
	Revision int64
	Fields   map[string]any
	Snapshot *LegacySnapshot
}

var legacyMemoryTables = []string{
	"schema_version", "memories", "memory_concepts", "memory_revisions",
	"memory_sources", "memory_verifications", "memory_relationships",
	"memory_concept_tombstones", "memory_gateway_sync",
	"project_gateway_sync_state", "memory_gateway_delete_queue", "gateway_sync_identity",
}

// ReadLegacyMemory verifies the supported v13 export and every retained revision
// hash before a destination plan is constructed. It does not reinterpret legacy
// scope, identity, nullable values or sync endpoints as destination authority.
func ReadLegacyMemory(ctx context.Context, path string) (*LegacyMemorySource, error) {
	snapshot, err := storage.ReadSQLiteTables(ctx, path, legacyMemoryTables)
	if err != nil {
		return nil, err
	}
	versions, err := legacyRows(snapshot.Tables["schema_version"])
	if err != nil {
		return nil, err
	}
	version := int64(0)
	for _, row := range versions {
		number, ok := row["version"].(int64)
		if !ok || number < 1 || number > 13 {
			return nil, fmt.Errorf("unsupported agent-memory schema version")
		}
		version = max(version, number)
	}
	if version != 13 {
		return nil, fmt.Errorf("agent-memory import requires a v13 standalone export; found v%d", version)
	}
	result := &LegacyMemorySource{SHA256: snapshot.SHA256, Memories: make(map[string]LegacyMemory), Metadata: snapshot.Tables}
	rows, err := legacyRows(snapshot.Tables["memories"])
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		id, ok := row["id"].(string)
		if !ok || ValidateRecordID(id) != nil {
			return nil, fmt.Errorf("legacy memory has an invalid ID")
		}
		if _, exists := result.Memories[id]; exists {
			return nil, fmt.Errorf("duplicate legacy memory ID %s", id)
		}
		// This is domain policy: embeddings are rebuilt, while every other
		// source column is retained, including unknown metadata and nulls.
		delete(row, "embedding")
		result.Memories[id] = LegacyMemory{Fields: row}
	}
	delete(result.Metadata, "memories")
	rows, err = legacyRows(snapshot.Tables["memory_revisions"])
	if err != nil {
		return nil, err
	}
	revisions := make(map[string]map[int64]*LegacySnapshot)
	for _, row := range rows {
		id, idOK := row["memory_id"].(string)
		number, numberOK := row["revision"].(int64)
		raw, rawOK := row["snapshot_json"].(string)
		hash, hashOK := row["content_hash"].(string)
		if !idOK || !numberOK || number <= 0 || !rawOK || !hashOK {
			return nil, fmt.Errorf("invalid legacy revision identity or snapshot fields")
		}
		if _, found := result.Memories[id]; !found {
			return nil, fmt.Errorf("legacy revision references missing memory %s", id)
		}
		parsed, err := ParseLegacySnapshot([]byte(raw), hash)
		if err != nil {
			return nil, fmt.Errorf("legacy memory %s revision %d: %w", id, number, err)
		}
		var identity struct {
			AgentMemory struct {
				ID string `json:"id"`
			} `json:"x-agent-memory"`
		}
		if err := json.Unmarshal(parsed.Fields["okf"], &identity); err != nil || identity.AgentMemory.ID != id {
			return nil, fmt.Errorf("legacy revision snapshot identity does not match %s", id)
		}
		if revisions[id] == nil {
			revisions[id] = make(map[int64]*LegacySnapshot)
		}
		if revisions[id][number] != nil {
			return nil, fmt.Errorf("duplicate legacy revision %s/%d", id, number)
		}
		revisions[id][number] = parsed
		result.Revisions = append(result.Revisions, LegacyMemoryRevision{MemoryID: id, Revision: number, Fields: row, Snapshot: parsed})
	}
	delete(result.Metadata, "memory_revisions")
	rows, err = legacyRows(snapshot.Tables["memory_concepts"])
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		id, idOK := row["memory_id"].(string)
		number, numberOK := row["current_revision"].(int64)
		memory, found := result.Memories[id]
		if !idOK || !numberOK || !found || number <= 0 || revisions[id][number] == nil {
			return nil, fmt.Errorf("legacy concept has no matching current revision for %s", id)
		}
		memory.CurrentRevision, memory.Snapshot = number, revisions[id][number]
		result.Memories[id] = memory
	}
	return result, nil
}

func legacyRows(table storage.SQLiteTable) ([]map[string]any, error) {
	rows := make([]map[string]any, 0, len(table.Rows))
	for _, values := range table.Rows {
		if len(values) != len(table.Columns) {
			return nil, fmt.Errorf("invalid legacy table row width")
		}
		row := make(map[string]any, len(values))
		for i, column := range table.Columns {
			row[column] = values[i]
		}
		rows = append(rows, row)
	}
	return rows, nil
}
