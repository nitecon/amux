package memory

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"time"

	"github.com/nitecon/amux/storage"
)

func copySnapshot(source storage.GatewayMemory, snapshot *LegacySnapshot, id, target string, now time.Time) (*LegacySnapshot, error) {
	n := json.RawMessage("null")
	stringValue := func(v string) json.RawMessage { return appendLegacyJSONString(nil, v) }
	fields := map[string]json.RawMessage{"body": stringValue(source.Content), "content_raw": n, "tags": mustJSONRaw(source.Tags), "project": stringValue(target), "agent": n, "source_file": n, "memory_type": stringValue(source.MemoryType), "superseded_by": n, "condenser_version": n}
	if snapshot != nil {
		for _, name := range []string{"content_raw", "tags", "agent", "source_file", "condenser_version"} {
			fields[name] = snapshot.Fields[name]
		}
	} else {
		descriptionFields := []string{"agent", "source_file", "content_raw", "condenser_version"}
		selected, err := currentPlainImportDescription(source)
		if err != nil {
			return nil, err
		}
		// An older receipt cannot establish current source metadata. The
		// copy uses canonical content and leaves those fields unset.
		for _, name := range descriptionFields {
			if raw, present := selected[name]; present {
				var value *string
				if json.Unmarshal(raw, &value) != nil {
					return nil, fmt.Errorf("invalid source import %s", name)
				}
				fields[name] = raw
			}
		}
	}
	var agent *string
	if err := json.Unmarshal(fields["agent"], &agent); err != nil {
		return nil, err
	}
	producer := "agent-memory"
	if agent != nil {
		producer = *agent
	}
	derived := deriveMemoryContent(source.Content)
	derivedFields := []any{}
	if derived.description != nil {
		derivedFields = append(derivedFields, "description")
	}
	if len(derived.sources) > 0 {
		derivedFields = append(derivedFields, "sources")
	}
	if derived.title != nil {
		derivedFields = append(derivedFields, "title")
	}
	extensions := map[string]any{}
	if len(derivedFields) > 0 {
		extensions["x-agent-memory-derived"] = map[string]any{"by": "agent-memory/enrich@1", "fields": derivedFields}
	}
	ext, err := semanticJSON(extensions)
	if err != nil {
		return nil, err
	}
	scope := "project"
	if target == GlobalScopeIdent {
		scope = "global"
	}
	identity := map[string]json.RawMessage{"id": stringValue(id), "memory_type": stringValue(source.MemoryType), "project": stringValue(target), "scope": stringValue(scope)}
	title, description := n, n
	if derived.title != nil {
		title = stringValue(*derived.title)
	}
	if derived.description != nil {
		description = stringValue(*derived.description)
	}
	okf := map[string]json.RawMessage{"type": stringValue("Agent Memory/" + source.MemoryType), "title": title, "description": description, "resource": n, "status": stringValue("stable"), "stale_after": n, "generated_by": fields["agent"], "generated_at": stringValue(now.Format("2006-01-02T15:04:05.999999999-07:00")), "extensions": ext, "x-agent-memory": appendLegacyOrderedObject(nil, identity, legacyAgentMemoryFieldOrder)}
	fields["okf"] = appendLegacyOrderedObject(nil, okf, legacyOKFFieldOrder)
	sources := []json.RawMessage{}
	for i, resource := range derived.sources {
		item := map[string]json.RawMessage{"source_key": stringValue(derivedMemorySourceKey(resource)), "ordinal": json.RawMessage(fmt.Sprint(i)), "resource": stringValue(resource), "title": n, "author": n, "usage_count": n, "usage_window_from": n, "usage_window_to": n, "last_modified": n, "metadata": json.RawMessage(`{"derived_by":"agent-memory/enrich@1"}`)}
		sources = append(sources, appendLegacyOrderedObject(nil, item, []string{"source_key", "ordinal", "resource", "title", "author", "usage_count", "usage_window_from", "usage_window_to", "last_modified", "metadata"}))
	}
	fields["sources"], err = json.Marshal(sources)
	if err != nil {
		return nil, err
	}
	fields["verifications"] = json.RawMessage("[]")
	edge := map[string]json.RawMessage{"dst_memory_id": stringValue(source.ID), "dst_ref": stringValue(source.ID), "relation": stringValue("derived_from"), "confidence": stringValue("asserted"), "producer": stringValue(producer), "ordinal": json.RawMessage("0"), "metadata": json.RawMessage("{}")}
	fields["relationships"] = append(append([]byte{'['}, appendLegacyOrderedObject(nil, edge, []string{"dst_memory_id", "dst_ref", "relation", "confidence", "producer", "ordinal", "metadata"})...), ']')
	raw := appendLegacyOrderedObject(nil, fields, legacySnapshotFieldOrder)
	sum := sha256.Sum256(raw)
	return ParseLegacySnapshot(raw, fmt.Sprintf("%x", sum))
}

// currentPlainImportDescription shares the verified-revision and ambiguity
// rules used by copy and plain-record OKF bootstrap.
func currentPlainImportDescription(record storage.GatewayMemory) (map[string]json.RawMessage, error) {
	var root map[string]json.RawMessage
	var marker struct {
		Kind string `json:"kind"`
	}
	if json.Unmarshal(gatewayMemoryProvenance(record.Provenance), &root) != nil || json.Unmarshal(root[importProvenanceKey], &marker) != nil || marker.Kind != "agent-memory-import-v1" {
		return nil, nil
	}
	var imported importProvenance
	if json.Unmarshal(root[importProvenanceKey], &imported) != nil || imported.Sources == nil {
		return nil, fmt.Errorf("invalid source import metadata")
	}
	names := []string{"agent", "source_file", "content_raw", "condenser_version"}
	var selected map[string]json.RawMessage
	for _, stamp := range imported.Sources {
		if stamp.Revision != record.ServerRevision || stamp.SnapshotJSON != "" {
			continue
		}
		var metadata map[string]json.RawMessage
		if json.Unmarshal(stamp.Metadata, &metadata) != nil || metadata == nil {
			return nil, fmt.Errorf("invalid source import metadata")
		}
		hasDescription := false
		for _, name := range names {
			if _, present := metadata[name]; present {
				hasDescription = true
				break
			}
		}
		if !hasDescription {
			continue
		}
		if selected != nil {
			for _, name := range names {
				if !bytes.Equal(selected[name], metadata[name]) {
					return nil, fmt.Errorf("ambiguous source import metadata")
				}
			}
		}
		selected = metadata
	}
	return selected, nil
}
