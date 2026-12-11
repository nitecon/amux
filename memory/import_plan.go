package memory

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"sort"
	"strings"
	"time"

	projectid "github.com/nitecon/amux/identity/project"
)

// LegacyProjectMapping explicitly maps one source project value, including
// SQL NULL, to a gateway project or __global__. No path or basename is inferred.
type LegacyProjectMapping struct {
	Source      *string `json:"source"`
	Destination string  `json:"destination"`
}

type LegacyGatewayMapping struct {
	GatewayID    string `json:"gateway_id"`
	BaseRevision int64  `json:"base_revision"`
}

type LegacyImportOptions struct {
	SourceNamespace string                          `json:"source_namespace"`
	Projects        []LegacyProjectMapping          `json:"projects"`
	Records         map[string]LegacyGatewayMapping `json:"records,omitempty"`
	ExcludedIDs     []string                        `json:"excluded_ids,omitempty"`
}

type LegacyImportBatch struct {
	ProjectIdent string               `json:"project_ident"`
	Request      ImportCurrentRequest `json:"request"`
}

// PlanLegacyMemory constructs bounded, deterministically ordered requests from
// a verified source. It performs no writes and makes no project or ID guesses.
func PlanLegacyMemory(source *LegacyMemorySource, options LegacyImportOptions) ([]LegacyImportBatch, error) {
	if source == nil || !validMemoryHash(source.SHA256) || options.SourceNamespace == "" || options.SourceNamespace != strings.TrimSpace(options.SourceNamespace) || len(options.SourceNamespace) > 256 {
		return nil, fmt.Errorf("invalid legacy source or namespace")
	}
	// Explicit exclusions account for approved deletions without editing the
	// frozen source or accidentally resurrecting a record on a later retry.
	selected := *source
	selected.Memories = make(map[string]LegacyMemory, len(source.Memories))
	for id, row := range source.Memories {
		selected.Memories[id] = row
	}
	for _, id := range options.ExcludedIDs {
		if _, found := selected.Memories[id]; !found || ValidateRecordID(id) != nil {
			return nil, fmt.Errorf("invalid or duplicate excluded source memory")
		}
		if _, mapped := options.Records[id]; mapped {
			return nil, fmt.Errorf("excluded source memory also has a gateway mapping")
		}
		delete(selected.Memories, id)
	}
	source = &selected
	if err := rejectLegacyDeletionAmbiguity(source); err != nil {
		return nil, err
	}
	type scopeKey struct {
		valid bool
		value string
	}
	mappings := make(map[scopeKey]string, len(options.Projects))
	for _, m := range options.Projects {
		key := scopeKey{}
		if m.Source != nil {
			key = scopeKey{true, *m.Source}
		}
		if m.Destination == "" || projectid.NormalizeIdent(m.Destination) != m.Destination {
			return nil, fmt.Errorf("invalid destination project")
		}
		if _, exists := mappings[key]; exists {
			return nil, fmt.Errorf("duplicate source project mapping")
		}
		mappings[key] = m.Destination
	}
	for id, mapping := range options.Records {
		if _, exists := source.Memories[id]; !exists || ValidateRecordID(id) != nil || ValidateRecordID(mapping.GatewayID) != nil || mapping.BaseRevision < 1 {
			return nil, fmt.Errorf("invalid explicit record mapping")
		}
	}
	targetIDs := make(map[string]string, len(source.Memories))
	for id := range source.Memories {
		target := id
		if mapping, ok := options.Records[id]; ok {
			target = mapping.GatewayID
		}
		if other, exists := targetIDs[target]; exists && other != id {
			return nil, fmt.Errorf("distinct source memories map to the same gateway ID")
		}
		targetIDs[target] = id
	}
	ids := make([]string, 0, len(source.Memories))
	for id := range source.Memories {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	groups := make(map[string][]ImportCurrentItem)
	for _, id := range ids {
		row := source.Memories[id]
		fields := row.Fields
		rowID, ok := fields["id"].(string)
		if ValidateRecordID(id) != nil || !ok || rowID != id {
			return nil, fmt.Errorf("invalid source memory identity")
		}
		value, exists := fields["project"]
		if !exists {
			return nil, fmt.Errorf("memory %s has no project field", id)
		}
		key := scopeKey{}
		if value != nil {
			project, ok := value.(string)
			if !ok {
				return nil, fmt.Errorf("memory %s has invalid project", id)
			}
			key = scopeKey{true, project}
		}
		target, ok := mappings[key]
		if !ok {
			return nil, fmt.Errorf("memory %s has no explicit project mapping", id)
		}
		item, err := planLegacyItem(id, row, target)
		if err != nil {
			return nil, fmt.Errorf("memory %s: %w", id, err)
		}
		if mapping, ok := options.Records[id]; ok {
			gatewayID, base := mapping.GatewayID, mapping.BaseRevision
			item.GatewayID, item.BaseRevision = &gatewayID, &base
		}
		stamp := importStamp{SourceSHA256: source.SHA256, LegacyID: id, SnapshotJSON: item.SnapshotJSON, SemanticHash: item.SemanticHash, SourceRevision: item.SourceRevision, Metadata: item.SourceMetadata, CreatedAt: item.CreatedAt, UpdatedAt: item.UpdatedAt, AccessCount: item.AccessCount, Revision: math.MaxInt64, MappedBase: item.BaseRevision}
		state, err := json.Marshal(importProvenance{Kind: "agent-memory-import-v1", Sources: map[string]importStamp{options.SourceNamespace + ":" + id: stamp}})
		if err != nil {
			return nil, err
		}
		minimumProvenance, err := json.Marshal(map[string]json.RawMessage{importProvenanceKey: state})
		if err != nil || len(minimumProvenance) > OKFMaxEnvelopeBytes {
			return nil, fmt.Errorf("memory %s exceeds import provenance limit", id)
		}
		groups[target] = append(groups[target], item)
	}
	projects := make([]string, 0, len(groups))
	for project := range groups {
		projects = append(projects, project)
	}
	sort.Strings(projects)
	batches := make([]LegacyImportBatch, 0)
	for _, project := range projects {
		request := ImportCurrentRequest{SourceNamespace: options.SourceNamespace, SourceSHA256: source.SHA256}
		flush := func() {
			batches = append(batches, LegacyImportBatch{ProjectIdent: project, Request: request})
			request.Memories = nil
		}
		for _, item := range groups[project] {
			request.Memories = append(request.Memories, item)
			wire, err := json.Marshal(request)
			if err != nil {
				return nil, err
			}
			if len(request.Memories) > PushBatchLimit || len(wire) > 2<<20 {
				request.Memories = request.Memories[:len(request.Memories)-1]
				if len(request.Memories) == 0 {
					return nil, fmt.Errorf("memory %s exceeds import wire limit", item.LegacyID)
				}
				flush()
				request.Memories = append(request.Memories, item)
				wire, err = json.Marshal(request)
				if err != nil || len(wire) > 2<<20 {
					return nil, fmt.Errorf("memory %s exceeds import wire limit", item.LegacyID)
				}
			}
		}
		if len(request.Memories) > 0 {
			flush()
		}
	}
	return batches, nil
}

func planLegacyItem(id string, row LegacyMemory, target string) (ImportCurrentItem, error) {
	fields := row.Fields
	content, ok := fields["content"].(string)
	if !ok {
		return ImportCurrentItem{}, fmt.Errorf("invalid content")
	}
	rawType, exists := fields["memory_type"]
	if !exists {
		return ImportCurrentItem{}, fmt.Errorf("missing memory type")
	}
	typ := "user"
	if rawType != nil {
		value, ok := rawType.(string)
		if !ok {
			return ImportCurrentItem{}, fmt.Errorf("invalid memory type")
		}
		if strings.TrimSpace(value) != "" {
			typ = value
		}
	}
	typ, err := normalizedGatewayMemoryType(typ, target == GlobalScopeIdent)
	if err != nil {
		return ImportCurrentItem{}, err
	}
	rawTags, exists := fields["tags"]
	if !exists {
		return ImportCurrentItem{}, fmt.Errorf("missing tags")
	}
	tags := []string{}
	if rawTags != nil {
		text, ok := rawTags.(string)
		if !ok || json.Unmarshal([]byte(text), &tags) != nil || tags == nil {
			return ImportCurrentItem{}, fmt.Errorf("invalid source tags")
		}
	}
	tags = cleanGatewayMemoryTags(tags)
	var access *int64
	value, exists := fields["access_count"]
	if !exists {
		return ImportCurrentItem{}, fmt.Errorf("missing access count")
	}
	if value != nil {
		number, ok := value.(int64)
		if !ok || number < 0 {
			return ImportCurrentItem{}, fmt.Errorf("invalid access count")
		}
		access = &number
	}
	created, err := legacyImportTime(fields, "created_at")
	if err != nil {
		return ImportCurrentItem{}, err
	}
	updated, err := legacyImportTime(fields, "updated_at")
	if err != nil {
		return ImportCurrentItem{}, err
	}
	metadata := make(map[string]any, len(fields))
	for key, value := range fields {
		switch v := value.(type) {
		case nil, string, int64, float64:
			metadata[key] = v
		case []byte:
			metadata[key] = map[string]string{"sqlite_blob_base64": base64.StdEncoding.EncodeToString(v)}
		default:
			return ImportCurrentItem{}, fmt.Errorf("unsupported source value for %s", key)
		}
	}
	if row.Snapshot != nil && row.Snapshot.OriginalHash != "" {
		if _, exists := metadata["_amux_snapshot_conversion"]; exists {
			return ImportCurrentItem{}, fmt.Errorf("source metadata conflicts with snapshot conversion receipt")
		}
		originalSum := sha256.Sum256(row.Snapshot.OriginalRaw)
		if row.Snapshot.OriginalHash != fmt.Sprintf("%x", originalSum) {
			return ImportCurrentItem{}, fmt.Errorf("converted snapshot source hash mismatch")
		}
		effectiveSum := sha256.Sum256(row.Snapshot.Raw)
		metadata["_amux_snapshot_conversion"] = map[string]string{
			"kind": "current-relational-fields", "source_sha256": row.Snapshot.OriginalHash,
			"effective_sha256": fmt.Sprintf("%x", effectiveSum),
		}
	}
	rawMetadata, err := json.Marshal(metadata)
	if err != nil || len(rawMetadata) > OKFMaxEnvelopeBytes {
		return ImportCurrentItem{}, fmt.Errorf("invalid or oversized source metadata")
	}
	item := ImportCurrentItem{LegacyID: id, Content: content, MemoryType: typ, Tags: tags, CreatedAt: created, UpdatedAt: updated, SourceMetadata: rawMetadata, AccessCount: access}
	if row.Snapshot == nil {
		if row.CurrentRevision != 0 {
			return ImportCurrentItem{}, fmt.Errorf("revision has no current snapshot")
		}
		return item, nil
	}
	if row.CurrentRevision < 1 {
		return ImportCurrentItem{}, fmt.Errorf("snapshot has no current revision")
	}
	sum := sha256.Sum256(row.Snapshot.Raw)
	item.SnapshotJSON, item.SemanticHash, item.SourceRevision = string(row.Snapshot.Raw), fmt.Sprintf("%x", sum), row.CurrentRevision
	parsed, err := ParseLegacySnapshot(row.Snapshot.Raw, item.SemanticHash)
	if err != nil {
		return ImportCurrentItem{}, err
	}
	envelope, err := LegacySnapshotEnvelope(parsed, item.SourceRevision)
	if err != nil {
		return ImportCurrentItem{}, fmt.Errorf("snapshot cannot be represented: %w", err)
	}
	envelope, err = ProjectLegacyOKFEnvelope(envelope, target)
	if err != nil {
		return ImportCurrentItem{}, fmt.Errorf("snapshot cannot be projected to destination: %w", err)
	}
	if err := validateGatewayMemoryOKF(PushItem{OKF: envelope, ConceptHash: &item.SemanticHash}); err != nil {
		return ImportCurrentItem{}, err
	}
	var snapshot struct {
		Body         string   `json:"body"`
		MemoryType   string   `json:"memory_type"`
		Tags         []string `json:"tags"`
		Project      *string  `json:"project"`
		SupersededBy *string  `json:"superseded_by"`
		OKF          struct {
			AgentMemory struct {
				ID string `json:"id"`
			} `json:"x-agent-memory"`
		} `json:"okf"`
	}
	if err := json.Unmarshal(parsed.Raw, &snapshot); err != nil || snapshot.OKF.AgentMemory.ID != id || snapshot.Body != content {
		return ImportCurrentItem{}, fmt.Errorf("current snapshot does not match source")
	}
	project, err := legacyNullableString(fields["project"])
	if err != nil || !reflect.DeepEqual(project, snapshot.Project) {
		return ImportCurrentItem{}, fmt.Errorf("current snapshot project differs from source")
	}
	if value, exists := fields["superseded_by"]; exists {
		superseded, err := legacyNullableString(value)
		if err != nil || !reflect.DeepEqual(superseded, snapshot.SupersededBy) {
			return ImportCurrentItem{}, fmt.Errorf("current snapshot supersession differs from source")
		}
	}
	snapshotType, err := normalizedGatewayMemoryType(snapshot.MemoryType, target == GlobalScopeIdent)
	if err != nil || snapshotType != typ || !equalImportTags(snapshot.Tags, tags) {
		return ImportCurrentItem{}, fmt.Errorf("current snapshot type or tags differ from source")
	}
	return item, nil
}

func legacyNullableString(value any) (*string, error) {
	if value == nil {
		return nil, nil
	}
	text, ok := value.(string)
	if !ok {
		return nil, fmt.Errorf("expected nullable string")
	}
	return &text, nil
}

func equalImportTags(a, b []string) bool {
	a = cleanGatewayMemoryTags(a)
	b = cleanGatewayMemoryTags(b)
	sort.Strings(a)
	sort.Strings(b)
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func legacyImportTime(fields map[string]any, key string) (*int64, error) {
	value, exists := fields[key]
	if !exists {
		return nil, fmt.Errorf("missing %s", key)
	}
	if value == nil {
		return nil, nil
	}
	text, ok := value.(string)
	if !ok {
		return nil, fmt.Errorf("invalid %s", key)
	}
	parsed, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		return nil, fmt.Errorf("invalid %s", key)
	}
	valueMs := parsed.UnixMilli()
	return &valueMs, nil
}
