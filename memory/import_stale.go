package memory

import (
	"encoding/json"
	"fmt"
)

// Retain fields owned by other producers while updating our known receipt fields.
func marshalImportProvenance(raw json.RawMessage, value importProvenance) (json.RawMessage, error) {
	fields := map[string]json.RawMessage{}
	sources := map[string]json.RawMessage{}
	if len(raw) != 0 {
		if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
			return nil, fmt.Errorf("invalid import provenance")
		}
		if err := json.Unmarshal(fields["sources"], &sources); err != nil || sources == nil {
			return nil, fmt.Errorf("invalid import source receipts")
		}
	}
	for key, value := range value.Sources {
		existing := map[string]json.RawMessage{}
		if raw, ok := sources[key]; ok {
			if err := json.Unmarshal(raw, &existing); err != nil || existing == nil {
				return nil, fmt.Errorf("invalid import source receipt")
			}
		}
		raw, err := json.Marshal(value)
		if err != nil {
			return nil, err
		}
		var known map[string]json.RawMessage
		if err := json.Unmarshal(raw, &known); err != nil {
			return nil, err
		}
		for name, field := range known {
			existing[name] = field
		}
		sources[key], err = json.Marshal(existing)
		if err != nil {
			return nil, err
		}
	}
	var err error
	fields["kind"], err = json.Marshal(value.Kind)
	if err != nil {
		return nil, err
	}
	fields["sources"], err = json.Marshal(sources)
	if err != nil {
		return nil, err
	}
	return json.Marshal(fields)
}

// scrubStaleImportBodies keeps current import receipts intact for source
// verification, but removes known old body copies from stale receipts.
func scrubStaleImportBodies(raw json.RawMessage, currentRevision int64, invalidateAll bool) (json.RawMessage, error) {
	var root map[string]json.RawMessage
	if json.Unmarshal(raw, &root) != nil || root == nil {
		return raw, nil
	}
	var marker struct {
		Kind string `json:"kind"`
	}
	receipt, ok := root[importProvenanceKey]
	if !ok || json.Unmarshal(receipt, &marker) != nil || marker.Kind != "agent-memory-import-v1" {
		return raw, nil
	}
	var fields map[string]json.RawMessage
	var sources map[string]json.RawMessage
	if json.Unmarshal(receipt, &fields) != nil || fields == nil || json.Unmarshal(fields["sources"], &sources) != nil || sources == nil {
		return nil, fmt.Errorf("invalid import provenance")
	}
	changed := false
	for key, source := range sources {
		var stamp map[string]json.RawMessage
		var revision int64
		if json.Unmarshal(source, &stamp) != nil || stamp == nil || json.Unmarshal(stamp["gateway_revision"], &revision) != nil || revision < 1 {
			return nil, fmt.Errorf("invalid import source receipt")
		}
		if !invalidateAll && revision == currentRevision {
			continue
		}
		var metadata map[string]json.RawMessage
		if json.Unmarshal(stamp["metadata"], &metadata) != nil || metadata == nil {
			return nil, fmt.Errorf("invalid import source metadata")
		}
		_, hasSnapshot := stamp["snapshot_json"]
		removed := hasSnapshot
		for _, name := range []string{"content", "content_raw", "agent", "source_file", "condenser_version", "superseded_by"} {
			if _, ok := metadata[name]; ok {
				delete(metadata, name)
				removed = true
			}
		}
		if !removed {
			continue
		}
		delete(stamp, "snapshot_json")
		var err error
		stamp["metadata"], err = json.Marshal(metadata)
		if err != nil {
			return nil, err
		}
		sources[key], err = json.Marshal(stamp)
		if err != nil {
			return nil, err
		}
		changed = true
	}
	if !changed {
		return raw, nil
	}
	var err error
	fields["sources"], err = json.Marshal(sources)
	if err != nil {
		return nil, err
	}
	root[importProvenanceKey], err = json.Marshal(fields)
	if err != nil {
		return nil, err
	}
	return json.Marshal(root)
}
