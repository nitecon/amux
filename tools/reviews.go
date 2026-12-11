// Review output and input contracts are adapted from agent-tools v2.0.0 (Apache-2.0).
package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// ReviewPayload reads one inline value or checkout-relative UTF-8 file.
func ReviewPayload(ctx context.Context, directory string, value, file *string, required bool) (*string, error) {
	if value != nil && file != nil {
		return nil, fmt.Errorf("inline value and file are mutually exclusive")
	}
	if file != nil {
		text, err := TextPayload(ctx, directory, *file)
		if err != nil {
			return nil, err
		}
		value = &text
	}
	if (required && value == nil) || (value != nil && strings.TrimSpace(*value) == "") {
		return nil, fmt.Errorf("body must not be empty")
	}
	return value, nil
}

// ReviewReadSet accepts one JSON value and preserves its raw numeric values.
func ReviewReadSet(ctx context.Context, directory string, value, file *string, required bool) (json.RawMessage, error) {
	text, err := ReviewPayload(ctx, directory, value, file, false)
	if err != nil {
		return nil, err
	}
	if text == nil {
		if required {
			return nil, fmt.Errorf("provide --read-set or --read-set-file")
		}
		return nil, nil
	}
	raw := json.RawMessage(*text)
	if !json.Valid(raw) {
		return nil, fmt.Errorf("read-set must be valid JSON")
	}
	return raw, nil
}

// RenderReviewContributions follows the pinned review listing while preserving
// fields and numbers from the validated gateway envelope.
func RenderReviewContributions(id string, raw json.RawMessage) (string, error) {
	var envelope struct {
		Data  []json.RawMessage `json:"data"`
		Chunk json.RawMessage   `json:"chunking_status"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return "", err
	}
	if envelope.Data == nil {
		return "", fmt.Errorf("invalid review response")
	}
	var out strings.Builder
	fmt.Fprintf(&out, "Design-review contributions for artifact %s\n", id)
	if len(envelope.Data) == 0 {
		out.WriteString("(none)\n")
	}
	for _, item := range envelope.Data {
		var values map[string]json.RawMessage
		if err := json.Unmarshal(item, &values); err != nil {
			return "", err
		}
		id := specValue(values["contribution_id"])
		if id == "-" {
			id = "unknown"
		}
		fmt.Fprintf(&out, "  [%s] phase=%s role=%s target=%s\n", id, specValue(values["phase"]), specValue(values["role"]), specValue(values["target_id"]))
		pretty, err := specJSON(item, true)
		if err != nil {
			return "", err
		}
		for _, line := range strings.Split(pretty, "\n") {
			fmt.Fprintf(&out, "    %s\n", line)
		}
	}
	if err := artifactChunkText(&out, envelope.Chunk); err != nil {
		return "", err
	}
	return out.String(), nil
}
