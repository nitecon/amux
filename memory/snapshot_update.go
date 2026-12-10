package memory

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"
)

var legacySnapshotFieldOrder = []string{
	"body", "content_raw", "tags", "project", "agent", "source_file", "memory_type",
	"superseded_by", "condenser_version", "okf", "sources", "verifications", "relationships",
}

var legacyOKFFieldOrder = []string{
	"type", "title", "description", "resource", "status", "stale_after", "generated_by",
	"generated_at", "extensions", "x-agent-memory",
}

var legacyAgentMemoryFieldOrder = []string{"id", "memory_type", "project", "scope"}

// UpdateLegacySnapshot applies the mutable fields of the pinned memory update
// operation to a verified semantic snapshot. Nil inputs preserve their fields.
// Every update clears supersession. A real change clears verifications; a
// semantic no-op returns the original bytes and hash unchanged.
func UpdateLegacySnapshot(snapshot *LegacySnapshot, content *string, memoryType *string, tags *[]string) (*LegacySnapshot, bool, error) {
	if snapshot == nil {
		return nil, false, fmt.Errorf("legacy snapshot is required")
	}
	sum := sha256.Sum256(snapshot.Raw)
	verified, err := ParseLegacySnapshot(snapshot.Raw, hex.EncodeToString(sum[:]))
	if err != nil {
		return nil, false, fmt.Errorf("verify legacy snapshot before update: %w", err)
	}
	fields := verified.Fields
	if err := validateUpdateSnapshotShape(fields); err != nil {
		return nil, false, err
	}
	oldNull, oldTags, err := legacySnapshotTags(fields["tags"])
	if err != nil {
		return nil, false, err
	}

	body, err := legacyString(fields["body"], "body")
	if err != nil {
		return nil, false, err
	}
	rawChanged := !legacyJSONNull(fields["content_raw"])
	semanticChanged := false
	fields["content_raw"] = json.RawMessage("null")
	if content != nil {
		if !utf8.ValidString(*content) {
			return nil, false, fmt.Errorf("updated content must be valid UTF-8")
		}
		if *content != body {
			semanticChanged = true
			fields["body"] = appendLegacyJSONString(nil, *content)
		}
	}

	if tags != nil {
		nextTags := append([]string(nil), (*tags)...)
		for _, tag := range nextTags {
			if !utf8.ValidString(tag) {
				return nil, false, fmt.Errorf("updated tag must be valid UTF-8")
			}
		}
		sort.Strings(nextTags)
		nextTags = compactStrings(nextTags)
		if oldNull || !sameStrings(oldTags, nextTags) {
			semanticChanged = true
			fields["tags"] = appendLegacyStringArray(nil, nextTags)
		}
	}

	okf, err := legacyJSONObject(fields["okf"], "okf")
	if err != nil {
		return nil, false, err
	}
	metadata, err := legacyJSONObject(okf["x-agent-memory"], "okf.x-agent-memory")
	if err != nil {
		return nil, false, err
	}
	if memoryType != nil {
		if !utf8.ValidString(*memoryType) {
			return nil, false, fmt.Errorf("updated memory type must be valid UTF-8")
		}
		nextType := strings.TrimSpace(*memoryType)
		if nextType == "" {
			nextType = "user"
		}
		oldType, err := legacyString(fields["memory_type"], "memory_type")
		if err != nil {
			return nil, false, err
		}
		oldOKFType, err := legacyString(okf["type"], "okf.type")
		if err != nil {
			return nil, false, err
		}
		oldMetadataType, err := legacyString(metadata["memory_type"], "okf.x-agent-memory.memory_type")
		if err != nil {
			return nil, false, err
		}
		nextOKFType := "Agent Memory/" + nextType
		if oldType != nextType || oldOKFType != nextOKFType || oldMetadataType != nextType {
			semanticChanged = true
			fields["memory_type"] = appendLegacyJSONString(nil, nextType)
			okf["type"] = appendLegacyJSONString(nil, nextOKFType)
			metadata["memory_type"] = appendLegacyJSONString(nil, nextType)
		}
	}

	if !legacyJSONNull(fields["superseded_by"]) {
		semanticChanged = true
		fields["superseded_by"] = json.RawMessage("null")
	}
	if !rawChanged && !semanticChanged {
		return verified, false, nil
	}
	if semanticChanged {
		fields["verifications"] = json.RawMessage("[]")
		okf["x-agent-memory"] = appendLegacyOrderedObject(nil, metadata, legacyAgentMemoryFieldOrder)
		fields["okf"] = appendLegacyOrderedObject(nil, okf, legacyOKFFieldOrder)
	}
	raw := appendLegacyOrderedObject(nil, fields, legacySnapshotFieldOrder)
	newHash := sha256.Sum256(raw)
	updated, err := ParseLegacySnapshot(raw, hex.EncodeToString(newHash[:]))
	if err != nil {
		return nil, false, fmt.Errorf("validate updated legacy snapshot: %w", err)
	}
	return updated, true, nil
}

func validateUpdateSnapshotShape(fields map[string]json.RawMessage) error {
	if err := exactLegacyFields(fields, legacySnapshotFieldOrder, "snapshot"); err != nil {
		return err
	}
	okf, err := legacyJSONObject(fields["okf"], "okf")
	if err != nil {
		return err
	}
	if err := exactLegacyFields(okf, legacyOKFFieldOrder, "okf"); err != nil {
		return err
	}
	metadata, err := legacyJSONObject(okf["x-agent-memory"], "okf.x-agent-memory")
	if err != nil {
		return err
	}
	if err := exactLegacyFields(metadata, legacyAgentMemoryFieldOrder, "okf.x-agent-memory"); err != nil {
		return err
	}
	for _, item := range []struct {
		name  string
		order []string
	}{
		{"sources", []string{"source_key", "ordinal", "resource", "title", "author", "usage_count", "usage_window_from", "usage_window_to", "last_modified", "metadata"}},
		{"verifications", []string{"actor", "verified_at", "verification_kind", "metadata"}},
		{"relationships", []string{"dst_memory_id", "dst_ref", "relation", "confidence", "producer", "ordinal", "metadata"}},
	} {
		var entries []json.RawMessage
		if err := json.Unmarshal(fields[item.name], &entries); err != nil {
			return fmt.Errorf("legacy %s must be an array: %w", item.name, err)
		}
		for i, entry := range entries {
			object, err := legacyJSONObject(entry, item.name)
			if err != nil {
				return err
			}
			if err := exactLegacyFields(object, item.order, fmt.Sprintf("%s[%d]", item.name, i)); err != nil {
				return err
			}
		}
	}
	return nil
}

func exactLegacyFields(fields map[string]json.RawMessage, ordered []string, where string) error {
	if len(fields) != len(ordered) {
		return fmt.Errorf("unsupported legacy %s fields; refusing lossy update", where)
	}
	for _, key := range ordered {
		if _, ok := fields[key]; !ok {
			return fmt.Errorf("legacy %s is missing field %q", where, key)
		}
	}
	return nil
}

func legacySnapshotTags(raw json.RawMessage) (bool, []string, error) {
	if legacyJSONNull(raw) {
		return true, nil, nil
	}
	var values []json.RawMessage
	if err := json.Unmarshal(raw, &values); err != nil || values == nil {
		return false, nil, fmt.Errorf("legacy snapshot tags must be null or a string array")
	}
	tags := make([]string, len(values))
	for i, value := range values {
		if len(value) == 0 || value[0] != '"' {
			return false, nil, fmt.Errorf("legacy snapshot tag %d must be a string", i)
		}
		if err := json.Unmarshal(value, &tags[i]); err != nil || !utf8.ValidString(tags[i]) {
			return false, nil, fmt.Errorf("legacy snapshot tag %d must be a valid string", i)
		}
	}
	sort.Strings(tags)
	return false, compactStrings(tags), nil
}

func compactStrings(values []string) []string {
	if len(values) < 2 {
		return values
	}
	out := values[:1]
	for _, value := range values[1:] {
		if value != out[len(out)-1] {
			out = append(out, value)
		}
	}
	return out
}

func sameStrings(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}

func appendLegacyOrderedObject(dst []byte, fields map[string]json.RawMessage, order []string) []byte {
	dst = append(dst, '{')
	for i, key := range order {
		if i != 0 {
			dst = append(dst, ',')
		}
		dst = appendLegacyJSONString(dst, key)
		dst = append(dst, ':')
		dst = append(dst, bytes.TrimSpace(fields[key])...)
	}
	return append(dst, '}')
}

func appendLegacyStringArray(dst []byte, values []string) []byte {
	dst = append(dst, '[')
	for i, value := range values {
		if i != 0 {
			dst = append(dst, ',')
		}
		dst = appendLegacyJSONString(dst, value)
	}
	return append(dst, ']')
}

// appendLegacyJSONString follows serde_json's default string escaping without
// Go's HTML or U+2028/U+2029 escapes, which are part of the source hash.
func appendLegacyJSONString(dst []byte, value string) []byte {
	dst = append(dst, '"')
	const digits = "0123456789abcdef"
	for _, r := range value {
		switch r {
		case '"', '\\':
			dst = append(dst, '\\', byte(r))
		case '\b':
			dst = append(dst, '\\', 'b')
		case '\f':
			dst = append(dst, '\\', 'f')
		case '\n':
			dst = append(dst, '\\', 'n')
		case '\r':
			dst = append(dst, '\\', 'r')
		case '\t':
			dst = append(dst, '\\', 't')
		default:
			if r < 0x20 {
				dst = append(dst, '\\', 'u', '0', '0', digits[byte(r)>>4], digits[byte(r)&0x0f])
			} else {
				dst = utf8.AppendRune(dst, r)
			}
		}
	}
	return append(dst, '"')
}
