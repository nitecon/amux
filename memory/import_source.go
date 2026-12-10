package memory

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/nitecon/amux/storage"
)

// LegacyMemorySource is a verified export, not permission to write a destination
// or remove a source. Working context and derived search data are excluded.
type LegacyMemorySource struct {
	SHA256   string
	Memories map[string]LegacyMemory
	Metadata map[string]storage.SQLiteTable
}

type LegacyMemory struct {
	Fields          map[string]any
	CurrentRevision int64
	Snapshot        *LegacySnapshot
}

var legacyMemoryTables = []string{
	"schema_version", "memories", "memory_concepts", "memory_revisions",
	"memory_sources", "memory_verifications", "memory_relationships",
	"memory_concept_tombstones", "memory_gateway_sync",
	"project_gateway_sync_state", "memory_gateway_delete_queue", "gateway_sync_identity",
}

// ReadLegacyMemory verifies the supported v13 export and each selected current
// snapshot hash before a destination plan is constructed. It does not reinterpret legacy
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
	rows, err = legacyRows(snapshot.Tables["memory_concepts"])
	if err != nil {
		return nil, err
	}
	current := make(map[string]int64, len(rows))
	conceptFields := make(map[string]map[string]any, len(rows))
	for _, row := range rows {
		id, idOK := row["memory_id"].(string)
		number, numberOK := row["current_revision"].(int64)
		_, found := result.Memories[id]
		if !idOK || !numberOK || !found || number <= 0 {
			return nil, fmt.Errorf("legacy concept has invalid current revision")
		}
		if _, duplicate := current[id]; duplicate {
			return nil, fmt.Errorf("duplicate legacy concept for %s", id)
		}
		current[id] = number
		conceptFields[id] = row
	}
	rows, err = legacyRows(snapshot.Tables["memory_revisions"])
	if err != nil {
		return nil, err
	}
	selected := make(map[string]*LegacySnapshot, len(current))
	for _, row := range rows {
		id, idOK := row["memory_id"].(string)
		number, numberOK := row["revision"].(int64)
		if !idOK || !numberOK || current[id] != number || number <= 0 {
			continue
		}
		raw, rawOK := row["snapshot_json"].(string)
		hash, hashOK := row["content_hash"].(string)
		if !rawOK || !hashOK {
			return nil, fmt.Errorf("invalid legacy revision identity or snapshot fields")
		}
		if selected[id] != nil {
			return nil, fmt.Errorf("duplicate legacy revision %s/%d", id, number)
		}
		parsed, err := ParseLegacySnapshot([]byte(raw), hash)
		if err != nil {
			parsed, err = convertSparseCurrentSnapshot(id, []byte(raw), hash, result.Memories[id].Fields, conceptFields[id], result.Metadata)
		}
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
		selected[id] = parsed
	}
	delete(result.Metadata, "memory_revisions")
	for id, number := range current {
		memory := result.Memories[id]
		if selected[id] == nil {
			return nil, fmt.Errorf("legacy concept has no matching current revision for %s", id)
		}
		memory.CurrentRevision, memory.Snapshot = number, selected[id]
		result.Memories[id] = memory
	}
	return result, nil
}

// convertSparseCurrentSnapshot supports only the approved sparse v13 current
// snapshot shape. It derives omitted values from the matching current rows;
// other sparse shapes and non-empty omitted relationship data remain unsupported.
func convertSparseCurrentSnapshot(id string, raw []byte, sourceHash string, memoryFields, conceptFields map[string]any, tables map[string]storage.SQLiteTable) (*LegacySnapshot, error) {
	sum := sha256.Sum256(raw)
	if sourceHash != hex.EncodeToString(sum[:]) {
		return nil, fmt.Errorf("legacy snapshot hash mismatch")
	}
	if !utf8.Valid(raw) || !json.Valid(raw) || !snapshotUnicodeEscapes(raw) {
		return nil, fmt.Errorf("invalid legacy snapshot JSON")
	}
	fields, err := snapshotObject(raw, nil)
	if err != nil {
		return nil, err
	}
	missing := []string{"condenser_version", "sources", "verifications", "relationships"}
	for key := range fields {
		for i, allowed := range missing {
			if key == allowed {
				missing = append(missing[:i], missing[i+1:]...)
				break
			}
		}
	}
	if len(missing) != 4 {
		if len(missing) > 0 {
			return nil, fmt.Errorf("missing legacy snapshot field %q", missing[0])
		}
		return nil, fmt.Errorf("unsupported sparse current snapshot shape")
	}
	if condenser, exists := memoryFields["condenser_version"]; !exists || condenser != nil {
		return nil, fmt.Errorf("cannot derive missing condenser_version from current source row")
	}
	for _, relation := range []struct{ table, key string }{
		{"memory_sources", "memory_id"},
		{"memory_verifications", "memory_id"},
		{"memory_relationships", "src_memory_id"},
	} {
		count, err := legacyRelatedRowCount(tables[relation.table], relation.key, id)
		if err != nil {
			return nil, fmt.Errorf("cannot derive missing %s from current source rows: %w", relation.table, err)
		}
		if count != 0 {
			return nil, fmt.Errorf("cannot convert sparse snapshot with current %s rows", relation.table)
		}
	}
	okf, err := legacyJSONObject(fields["okf"], "okf")
	if err != nil {
		return nil, err
	}
	okfMissing := []string{"title", "description", "resource", "stale_after", "generated_by", "generated_at", "extensions"}
	for key := range okf {
		for i, allowed := range okfMissing {
			if key == allowed {
				okfMissing = append(okfMissing[:i], okfMissing[i+1:]...)
				break
			}
		}
	}
	if len(okfMissing) != 7 {
		return nil, fmt.Errorf("unsupported sparse current OKF shape")
	}
	for _, key := range []string{"title", "description", "resource", "stale_after", "generated_by", "generated_at"} {
		value, exists := conceptFields[key]
		if !exists {
			return nil, fmt.Errorf("cannot derive missing OKF %s from current concept row", key)
		}
		encoded, err := legacyNullableJSON(value, key)
		if err != nil {
			return nil, err
		}
		okf[key] = encoded
	}
	extensions, ok := conceptFields["extensions_json"].(string)
	if !ok {
		return nil, fmt.Errorf("cannot derive missing OKF extensions from current concept row")
	}
	if json.Valid([]byte(extensions)) {
		okf["extensions"] = json.RawMessage(extensions)
	} else {
		encoded, err := json.Marshal(extensions)
		if err != nil {
			return nil, fmt.Errorf("invalid current concept extensions: %w", err)
		}
		okf["extensions"] = encoded
	}
	if err := compareSparseSnapshotWithCurrent(id, fields, okf, memoryFields, conceptFields); err != nil {
		return nil, err
	}
	fields["okf"], err = json.Marshal(okf)
	if err != nil {
		return nil, fmt.Errorf("serialize converted current OKF concept: %w", err)
	}
	fields["condenser_version"] = json.RawMessage("null")
	fields["sources"] = json.RawMessage("[]")
	fields["verifications"] = json.RawMessage("[]")
	fields["relationships"] = json.RawMessage("[]")
	effective, err := json.Marshal(fields)
	if err != nil {
		return nil, fmt.Errorf("serialize converted current snapshot: %w", err)
	}
	effectiveHash := sha256.Sum256(effective)
	parsed, err := ParseLegacySnapshot(effective, hex.EncodeToString(effectiveHash[:]))
	if err != nil {
		return nil, fmt.Errorf("validate converted current snapshot: %w", err)
	}
	parsed.OriginalRaw = bytes.Clone(raw)
	parsed.OriginalHash = sourceHash
	return parsed, nil
}

func legacyNullableJSON(value any, field string) (json.RawMessage, error) {
	if value == nil {
		return json.RawMessage("null"), nil
	}
	text, ok := value.(string)
	if !ok {
		return nil, fmt.Errorf("cannot derive missing %s from current source row", field)
	}
	encoded, err := json.Marshal(text)
	return encoded, err
}

func compareSparseSnapshotWithCurrent(id string, fields, okf map[string]json.RawMessage, memory, concept map[string]any) error {
	for _, field := range []struct{ snapshot, column string }{
		{"body", "content"}, {"content_raw", "content_raw"}, {"project", "project"},
		{"agent", "agent"}, {"source_file", "source_file"}, {"superseded_by", "superseded_by"},
	} {
		if raw, present := fields[field.snapshot]; present {
			value, exists := memory[field.column]
			if !exists {
				return fmt.Errorf("current source row is missing %s", field.column)
			}
			want, err := legacyNullableJSON(value, field.column)
			if err != nil || !legacyJSONEqual(raw, want) {
				return fmt.Errorf("current snapshot %s differs from source row", field.snapshot)
			}
		}
	}
	if raw, present := fields["memory_type"]; present {
		value, err := legacyString(raw, "memory_type")
		rawType, exists := memory["memory_type"]
		want, ok := rawType.(string)
		if !exists {
			return fmt.Errorf("current source row is missing memory_type")
		}
		if !ok || strings.TrimSpace(want) == "" {
			want = "user"
		}
		if err != nil || value != strings.TrimSpace(want) {
			return fmt.Errorf("current snapshot memory_type differs from source row")
		}
	}
	if raw, present := fields["tags"]; present {
		tags, exists := memory["tags"]
		if !exists {
			return fmt.Errorf("current source row is missing tags")
		}
		want, err := legacySourceTags(tags)
		var actualTags, expectedTags []string
		if err != nil || json.Unmarshal(raw, &actualTags) != nil || json.Unmarshal(want, &expectedTags) != nil || !sameLegacyTags(actualTags, expectedTags) {
			return fmt.Errorf("current snapshot tags differ from source row")
		}
	}
	for _, field := range []struct{ snapshot, column string }{
		{"type", "concept_type"}, {"status", "status"},
	} {
		if raw, present := okf[field.snapshot]; present {
			value, exists := concept[field.column]
			if !exists {
				return fmt.Errorf("current concept row is missing %s", field.column)
			}
			want, err := legacyNullableJSON(value, field.column)
			if err != nil || !legacyJSONEqual(raw, want) {
				return fmt.Errorf("current snapshot OKF %s differs from concept row", field.snapshot)
			}
		}
	}
	if raw, present := okf["extensions"]; present {
		text, ok := concept["extensions_json"].(string)
		if !ok {
			return fmt.Errorf("current concept extensions are invalid")
		}
		want := json.RawMessage(text)
		if !json.Valid(want) {
			want, _ = json.Marshal(text)
		}
		if !legacyJSONEqual(raw, want) {
			return fmt.Errorf("current snapshot OKF extensions differ from concept row")
		}
	}
	var identity map[string]json.RawMessage
	if err := json.Unmarshal(okf["x-agent-memory"], &identity); err != nil || identity == nil {
		return fmt.Errorf("invalid current snapshot OKF identity")
	}
	var metadata struct {
		ID         string `json:"id"`
		MemoryType string `json:"memory_type"`
		Scope      string `json:"scope"`
	}
	if err := json.Unmarshal(okf["x-agent-memory"], &metadata); err != nil || metadata.ID != id {
		return fmt.Errorf("current snapshot OKF identity differs from source row")
	}
	projectValue, exists := memory["project"]
	if !exists {
		return fmt.Errorf("current source row is missing project")
	}
	project, err := legacyNullableJSON(projectValue, "project")
	if err != nil {
		return err
	}
	rawProject := identity["project"]
	if len(rawProject) == 0 {
		rawProject = json.RawMessage("null")
	}
	if !legacyJSONEqual(rawProject, project) {
		return fmt.Errorf("current snapshot agent identity project differs from source row")
	}
	typ, ok := memory["memory_type"].(string)
	if !ok || strings.TrimSpace(typ) == "" {
		typ = "user"
	} else {
		typ = strings.TrimSpace(typ)
	}
	if metadata.MemoryType != typ {
		return fmt.Errorf("current snapshot agent identity type differs from source row")
	}
	scope := "project"
	if memory["project"] == nil {
		scope = "unscoped"
	} else if projectName, ok := memory["project"].(string); ok && projectName == GlobalScopeIdent {
		scope = "global"
	}
	if metadata.Scope != scope {
		return fmt.Errorf("current snapshot agent identity scope differs from source row")
	}
	return nil
}

func sameLegacyTags(a, b []string) bool {
	normalize := func(values []string) []string {
		sort.Strings(values)
		out := values[:0]
		for _, value := range values {
			if len(out) == 0 || out[len(out)-1] != value {
				out = append(out, value)
			}
		}
		return out
	}
	return reflect.DeepEqual(normalize(a), normalize(b))
}

func legacySourceTags(value any) (json.RawMessage, error) {
	if value == nil {
		return json.RawMessage("null"), nil
	}
	text, ok := value.(string)
	if !ok {
		return nil, fmt.Errorf("invalid source tags")
	}
	trimmed := strings.TrimSpace(text)
	var tags []string
	if len(trimmed) > 0 && trimmed[0] == '[' && json.Unmarshal([]byte(text), &tags) == nil && tags != nil {
		sort.Strings(tags)
		filtered := tags[:0]
		for _, tag := range tags {
			if len(filtered) == 0 || filtered[len(filtered)-1] != tag {
				filtered = append(filtered, tag)
			}
		}
		encoded, err := json.Marshal(filtered)
		return encoded, err
	}
	if json.Valid([]byte(text)) {
		return json.RawMessage(text), nil
	}
	encoded, err := json.Marshal(text)
	return encoded, err
}

func legacyJSONEqual(left, right json.RawMessage) bool {
	decode := func(raw json.RawMessage) (any, error) {
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		var value any
		err := decoder.Decode(&value)
		return value, err
	}
	a, errA := decode(left)
	b, errB := decode(right)
	return errA == nil && errB == nil && reflect.DeepEqual(a, b)
}

func legacyRelatedRowCount(table storage.SQLiteTable, key, id string) (int, error) {
	column := -1
	for i, name := range table.Columns {
		if name == key {
			column = i
			break
		}
	}
	if column < 0 {
		return 0, fmt.Errorf("missing %s column", key)
	}
	count := 0
	for _, row := range table.Rows {
		if len(row) != len(table.Columns) {
			return 0, fmt.Errorf("invalid row width")
		}
		if value, ok := row[column].(string); ok && value == id {
			count++
		}
	}
	return count, nil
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
