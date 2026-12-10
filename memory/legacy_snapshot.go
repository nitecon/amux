package memory

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"unicode/utf8"
)

// LegacySnapshot retains the exact serialized source revision and its fields.
// Its source hash is the SHA-256 of Raw, not the OKF codec's concept hash.
type LegacySnapshot struct {
	Raw    json.RawMessage
	Fields map[string]json.RawMessage

	// OriginalRaw and OriginalHash are set only when a narrowly supported
	// current-snapshot compatibility conversion was needed. Raw is the complete
	// effective snapshot used by import; these fields retain its source identity
	// without copying ordinary snapshots or treating the conversion as history.
	OriginalRaw  json.RawMessage
	OriginalHash string
}

// ParseLegacySnapshot validates a complete agent-memory revision snapshot
// against its source hash without normalizing its JSON or nested metadata.
func ParseLegacySnapshot(raw []byte, semanticHash string) (*LegacySnapshot, error) {
	sum := sha256.Sum256(raw)
	if semanticHash != hex.EncodeToString(sum[:]) {
		return nil, fmt.Errorf("legacy snapshot hash mismatch")
	}
	if !utf8.Valid(raw) || !json.Valid(raw) || !snapshotUnicodeEscapes(raw) {
		return nil, fmt.Errorf("invalid legacy snapshot JSON")
	}
	fields, err := snapshotObject(raw, map[string]byte{
		"body": 's', "content_raw": 'S', "tags": 'v', "project": 'S', "agent": 'S',
		"source_file": 'S', "memory_type": 's', "superseded_by": 'S', "condenser_version": 'S',
		"okf": 'o', "sources": 'a', "verifications": 'a', "relationships": 'a',
	})
	if err != nil {
		return nil, err
	}
	okf, err := snapshotObject(fields["okf"], map[string]byte{
		"type": 's', "title": 'S', "description": 'S', "resource": 'S', "status": 's',
		"stale_after": 'S', "generated_by": 'S', "generated_at": 'S', "extensions": 'v', "x-agent-memory": 'o',
	})
	if err != nil {
		return nil, err
	}
	if _, err = snapshotObject(okf["x-agent-memory"], map[string]byte{"id": 's', "memory_type": 's', "project": 'S', "scope": 's'}); err != nil {
		return nil, err
	}
	for _, schema := range []struct {
		name   string
		fields map[string]byte
	}{
		{"sources", map[string]byte{"source_key": 's', "ordinal": 'i', "resource": 's', "title": 'S', "author": 'S', "usage_count": 'I', "usage_window_from": 'S', "usage_window_to": 'S', "last_modified": 'S', "metadata": 'v'}},
		{"verifications", map[string]byte{"actor": 's', "verified_at": 's', "verification_kind": 'S', "metadata": 'v'}},
		{"relationships", map[string]byte{"dst_memory_id": 'S', "dst_ref": 's', "relation": 's', "confidence": 's', "producer": 's', "ordinal": 'I', "metadata": 'v'}},
	} {
		var items []json.RawMessage
		if err := json.Unmarshal(fields[schema.name], &items); err != nil {
			return nil, err
		}
		for _, item := range items {
			if _, err := snapshotObject(item, schema.fields); err != nil {
				return nil, fmt.Errorf("%s: %w", schema.name, err)
			}
		}
	}
	return &LegacySnapshot{Raw: bytes.Clone(raw), Fields: fields}, nil
}

// Go's JSON decoder replaces unpaired UTF-16 surrogates; serde_json rejects
// them. Check escaped strings without changing any original bytes.
func snapshotUnicodeEscapes(raw []byte) bool {
	inside := false
	for i := 0; i < len(raw); i++ {
		if !inside {
			if raw[i] == '"' {
				inside = true
			}
			continue
		}
		if raw[i] == '"' {
			inside = false
			continue
		}
		if raw[i] != '\\' {
			continue
		}
		i++
		if i >= len(raw) {
			return false
		}
		if raw[i] != 'u' {
			continue
		}
		if i+4 >= len(raw) {
			return false
		}
		unit, err := strconv.ParseUint(string(raw[i+1:i+5]), 16, 16)
		if err != nil {
			return false
		}
		i += 4
		if unit >= 0xdc00 && unit <= 0xdfff {
			return false
		}
		if unit >= 0xd800 && unit <= 0xdbff {
			if i+6 >= len(raw) || raw[i+1] != '\\' || raw[i+2] != 'u' {
				return false
			}
			low, err := strconv.ParseUint(string(raw[i+3:i+7]), 16, 16)
			if err != nil || low < 0xdc00 || low > 0xdfff {
				return false
			}
			i += 6
		}
	}
	return true
}

// The byte codes distinguish required strings/integers, nullable variants,
// objects, arrays and arbitrary serde JSON values.
func snapshotObject(raw []byte, schema map[string]byte) (map[string]json.RawMessage, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	tok, err := d.Token()
	if err != nil || tok != json.Delim('{') {
		return nil, fmt.Errorf("legacy snapshot requires an object")
	}
	fields := make(map[string]json.RawMessage)
	for d.More() {
		keyToken, err := d.Token()
		if err != nil {
			return nil, err
		}
		key, ok := keyToken.(string)
		if !ok {
			return nil, fmt.Errorf("invalid legacy snapshot key")
		}
		if _, exists := fields[key]; exists {
			return nil, fmt.Errorf("duplicate legacy snapshot field %q", key)
		}
		var value json.RawMessage
		if err := d.Decode(&value); err != nil {
			return nil, err
		}
		fields[key] = value
	}
	if _, err := d.Token(); err != nil {
		return nil, err
	}
	for key, kind := range schema {
		value, ok := fields[key]
		if !ok {
			return nil, fmt.Errorf("missing legacy snapshot field %q", key)
		}
		value = bytes.TrimSpace(value)
		if bytes.Equal(value, []byte("null")) && (kind == 'S' || kind == 'I' || kind == 'v') {
			continue
		}
		valid := false
		switch kind {
		case 's', 'S':
			var s string
			valid = len(value) > 0 && value[0] == '"' && json.Unmarshal(value, &s) == nil
		case 'i', 'I':
			_, err := strconv.ParseInt(string(value), 10, 64)
			valid = err == nil
		case 'o':
			valid = len(value) > 0 && value[0] == '{'
		case 'a':
			valid = len(value) > 0 && value[0] == '['
		case 'v':
			valid = json.Valid(value)
		}
		if !valid {
			return nil, fmt.Errorf("invalid legacy snapshot field %q", key)
		}
	}
	return fields, nil
}
