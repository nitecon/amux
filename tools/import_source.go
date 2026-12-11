package tools

import (
	"context"
	"fmt"
	"unicode/utf8"

	"github.com/nitecon/amux/storage"
)

// KnowledgeSource is a lossless snapshot of the pinned v2 knowledge tables.
// Column names, NULL, integer, text, real and blob values remain unchanged.
type KnowledgeSource struct {
	SHA256 string
	Tables map[string]storage.SQLiteTable
}

var knowledgeSourceColumns = map[string][]string{
	"schema_migrations": {"version", "applied_at"},
	"resources":         {"id", "project_id", "namespace", "external_id", "canonical_uri", "kind", "title", "description", "origin_kind", "origin_id", "authority", "status", "stale_after", "current_version_id", "created_at", "updated_at", "metadata_json"},
	"resource_versions": {"id", "resource_id", "revision", "source_format", "media_type", "body", "raw_metadata", "content_hash", "generated_by", "generated_at", "indexed_at"},
	"content_segments":  {"id", "resource_version_id", "ordinal", "title", "heading_path", "text", "start_line", "end_line", "start_byte", "end_byte", "token_count", "content_hash", "metadata_json"},
	"edges":             {"id", "src_resource_id", "dst_resource_id", "dst_ref", "relation", "confidence", "extractor", "source_resource_id", "source_version_id", "start_line", "end_line", "start_byte", "end_byte", "content_hash", "metadata_json"},
	"tags":              {"resource_id", "tag"},
	"provenance":        {"id", "resource_version_id", "source_resource_id", "source_ref", "author", "usage_count", "last_modified", "metadata_json"},
	"verifications":     {"id", "resource_version_id", "actor_resource_id", "verified_at", "verification_kind", "metadata_json"},
	"resource_aliases":  {"id", "project_id", "resource_id", "alias_uri", "reason"},
	"resource_access":   {"resource_id", "tool", "access_count", "first_access", "last_access"},
}

// ReadKnowledgeSource reads a standalone agent-knowledge v2 SQLite export.
// Derived file/symbol indexes are intentionally not included. Source schema
// version, migration records and required columns are checked.
func ReadKnowledgeSource(ctx context.Context, path string) (KnowledgeSource, error) {
	names := []string{"schema_migrations", "resources", "resource_versions", "content_segments", "edges", "tags", "provenance", "verifications", "resource_aliases", "resource_access"}
	snapshot, err := storage.ReadSQLiteTables(ctx, path, names)
	if err != nil {
		return KnowledgeSource{}, fmt.Errorf("read knowledge v2 source: %w", err)
	}
	if snapshot.UserVersion != 2 {
		return KnowledgeSource{}, fmt.Errorf("unsupported knowledge source schema version %d; expected 2", snapshot.UserVersion)
	}
	columns := make(map[string]map[string]int, len(names))
	for _, name := range names {
		table := snapshot.Tables[name]
		index := make(map[string]int, len(table.Columns))
		for i, col := range table.Columns {
			index[col] = i
		}
		for _, col := range knowledgeSourceColumns[name] {
			if _, ok := index[col]; !ok {
				return KnowledgeSource{}, fmt.Errorf("unsupported knowledge source: %s missing column %s", name, col)
			}
		}
		for _, row := range table.Rows {
			for i, value := range row {
				if text, ok := value.(string); ok && !utf8.ValidString(text) {
					return KnowledgeSource{}, fmt.Errorf("knowledge source %s.%s is not valid UTF-8", name, table.Columns[i])
				}
			}
		}
		columns[name] = index
	}
	value := func(table string, row []any, column string) any { return row[columns[table][column]] }
	versions := map[int64]bool{}
	for _, row := range snapshot.Tables["schema_migrations"].Rows {
		version, ok := value("schema_migrations", row, "version").(int64)
		if !ok || version < 1 || version > 2 || versions[version] {
			return KnowledgeSource{}, fmt.Errorf("unsupported knowledge source migration version")
		}
		versions[version] = true
	}
	if !versions[1] || !versions[2] {
		return KnowledgeSource{}, fmt.Errorf("unsupported knowledge source: expected schema migrations 1 and 2")
	}
	resources := make(map[int64]bool)
	for _, row := range snapshot.Tables["resources"].Rows {
		id, ok := value("resources", row, "id").(int64)
		if !ok || resources[id] {
			return KnowledgeSource{}, fmt.Errorf("invalid knowledge resource ID")
		}
		resources[id] = true
	}
	versionOwners := make(map[int64]int64)
	for _, row := range snapshot.Tables["resource_versions"].Rows {
		id, ok := value("resource_versions", row, "id").(int64)
		owner, valid := value("resource_versions", row, "resource_id").(int64)
		_, duplicate := versionOwners[id]
		if !ok || !valid || !resources[owner] || duplicate {
			return KnowledgeSource{}, fmt.Errorf("invalid knowledge resource version or owner")
		}
		versionOwners[id] = owner
	}
	for _, row := range snapshot.Tables["resources"].Rows {
		owner := value("resources", row, "id").(int64)
		pointer := value("resources", row, "current_version_id")
		if pointer == nil {
			continue
		}
		id, ok := pointer.(int64)
		actual, found := versionOwners[id]
		if !ok || !found || actual != owner {
			return KnowledgeSource{}, fmt.Errorf("invalid knowledge current-version pointer for resource %d", owner)
		}
	}
	for _, row := range snapshot.Tables["edges"].Rows {
		if value("edges", row, "dst_resource_id") == nil && value("edges", row, "dst_ref") == nil {
			return KnowledgeSource{}, fmt.Errorf("knowledge edge has no destination")
		}
	}
	refs := map[string]map[string]bool{
		"content_segments": {"resource_version_id": false},
		"edges":            {"src_resource_id": false, "dst_resource_id": true, "source_resource_id": false, "source_version_id": false},
		"tags":             {"resource_id": false}, "provenance": {"resource_version_id": false, "source_resource_id": true},
		"verifications":    {"resource_version_id": false, "actor_resource_id": false},
		"resource_aliases": {"resource_id": false}, "resource_access": {"resource_id": false},
	}
	for table, fields := range refs {
		for _, row := range snapshot.Tables[table].Rows {
			for col, nullable := range fields {
				v := value(table, row, col)
				if v == nil && nullable {
					continue
				}
				id, ok := v.(int64)
				if !ok {
					return KnowledgeSource{}, fmt.Errorf("invalid knowledge reference %s.%s", table, col)
				}
				found := resources[id]
				if col == "resource_version_id" || col == "source_version_id" {
					_, found = versionOwners[id]
				}
				if !found {
					return KnowledgeSource{}, fmt.Errorf("missing knowledge reference %s.%s", table, col)
				}
			}
		}
	}
	return KnowledgeSource{SHA256: snapshot.SHA256, Tables: snapshot.Tables}, nil
}
