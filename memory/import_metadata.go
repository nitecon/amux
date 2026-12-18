package memory

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"time"
)

// validateImportMetadata checks source columns when supplied. Unknown fields
// remain opaque; the snapshot keeps source scope separate from target scope.
func validateImportMetadata(item ImportCurrentItem, snapshot *LegacySnapshot, normalizedType string, global bool) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(item.SourceMetadata, &fields); err != nil || fields == nil {
		return fmt.Errorf("source metadata must be an object")
	}
	for _, field := range []struct{ key, want string }{{"id", item.LegacyID}, {"content", item.Content}} {
		if raw, ok := fields[field.key]; ok {
			var value string
			if len(raw) == 0 || raw[0] != '"' || json.Unmarshal(raw, &value) != nil || value != field.want {
				return fmt.Errorf("source %s differs", field.key)
			}
		}
	}
	if raw, ok := fields["memory_type"]; ok {
		var value *string
		if json.Unmarshal(raw, &value) != nil {
			return fmt.Errorf("invalid source memory_type")
		}
		typ := "user"
		if value != nil && strings.TrimSpace(*value) != "" {
			typ = *value
		}
		actual, err := normalizedGatewayMemoryType(typ, global)
		if err != nil || actual != normalizedType {
			return fmt.Errorf("source memory_type differs")
		}
	}
	if raw, ok := fields["tags"]; ok {
		var encoded *string
		if json.Unmarshal(raw, &encoded) != nil {
			return fmt.Errorf("invalid source tags")
		}
		tags := []string{}
		if encoded != nil && (json.Unmarshal([]byte(*encoded), &tags) != nil || tags == nil) {
			return fmt.Errorf("invalid source tags")
		}
		if !equalImportTags(tags, item.Tags) {
			return fmt.Errorf("source tags differ")
		}
	}
	for _, field := range []struct {
		key  string
		want *int64
	}{{"created_at", item.CreatedAt}, {"updated_at", item.UpdatedAt}} {
		if raw, ok := fields[field.key]; ok {
			var value any
			if json.Unmarshal(raw, &value) != nil {
				return fmt.Errorf("invalid source %s", field.key)
			}
			milliseconds, err := legacyImportTime(map[string]any{field.key: value}, field.key)
			if err != nil || !reflect.DeepEqual(milliseconds, field.want) {
				return fmt.Errorf("source %s differs", field.key)
			}
		}
	}
	var snapshotFields struct {
		Project      *string `json:"project"`
		SupersededBy *string `json:"superseded_by"`
	}
	if snapshot != nil && json.Unmarshal(snapshot.Raw, &snapshotFields) != nil {
		return fmt.Errorf("invalid source snapshot")
	}
	for _, field := range []struct {
		key  string
		want *string
	}{{"project", snapshotFields.Project}, {"superseded_by", snapshotFields.SupersededBy}} {
		if raw, ok := fields[field.key]; ok {
			var value *string
			if json.Unmarshal(raw, &value) != nil {
				return fmt.Errorf("invalid source %s", field.key)
			}
			if snapshot != nil && !reflect.DeepEqual(value, field.want) {
				return fmt.Errorf("source %s differs from snapshot", field.key)
			}
		}
	}
	return nil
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
