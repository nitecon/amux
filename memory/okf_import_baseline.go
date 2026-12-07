package memory

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
)

// ReadOKFImportBaselines accepts an export receipt or a UUID-to-revision map.
func ReadOKFImportBaselines(ctx context.Context, input io.Reader, project string) (map[string]int64, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if input == nil {
		return nil, fmt.Errorf("baseline input is required")
	}
	data, err := io.ReadAll(io.LimitReader(input, (4<<20)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > 4<<20 {
		return nil, fmt.Errorf("baseline file exceeds byte limit")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	token, err := dec.Token()
	if err != nil || token != json.Delim('{') {
		return nil, fmt.Errorf("baseline must be a JSON object")
	}
	fields := map[string]json.RawMessage{}
	for dec.More() {
		tok, e := dec.Token()
		if e != nil {
			return nil, e
		}
		key, ok := tok.(string)
		if !ok {
			return nil, fmt.Errorf("invalid baseline key")
		}
		if _, exists := fields[key]; exists {
			return nil, fmt.Errorf("duplicate baseline key %q", key)
		}
		var value json.RawMessage
		if e = dec.Decode(&value); e != nil {
			return nil, e
		}
		fields[key] = value
	}
	if _, err = dec.Token(); err != nil {
		return nil, err
	}
	var extra any
	if err = dec.Decode(&extra); err != io.EOF {
		return nil, fmt.Errorf("invalid baseline JSON")
	}
	result := map[string]int64{}
	if raw, receipt := fields["items"]; receipt {
		var receiptProject string
		if json.Unmarshal(fields["project_ident"], &receiptProject) != nil || receiptProject != project {
			return nil, fmt.Errorf("baseline receipt scope differs")
		}
		var items []OKFExportItem
		if json.Unmarshal(raw, &items) != nil || items == nil {
			return nil, fmt.Errorf("invalid baseline receipt items")
		}
		for _, item := range items {
			if ValidateRecordID(item.GatewayMemoryID) != nil || item.ServerRevision < 1 {
				return nil, fmt.Errorf("invalid baseline receipt entry")
			}
			if _, exists := result[item.GatewayMemoryID]; exists {
				return nil, fmt.Errorf("duplicate baseline receipt ID")
			}
			result[item.GatewayMemoryID] = item.ServerRevision
		}
	} else {
		for id, raw := range fields {
			var revision int64
			if ValidateRecordID(id) != nil || json.Unmarshal(raw, &revision) != nil || revision < 1 {
				return nil, fmt.Errorf("invalid baseline entry")
			}
			result[id] = revision
		}
	}
	return result, nil
}
