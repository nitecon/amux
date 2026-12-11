package tools

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// Spec output layout is adapted from agent-tools v2.0.0 (Apache-2.0).
func specJSON(raw json.RawMessage, pretty bool) (string, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return "", err
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if pretty {
		enc.SetIndent("", "  ")
	}
	if err := enc.Encode(value); err != nil {
		return "", err
	}
	return strings.TrimSuffix(out.String(), "\n"), nil
}
func specValue(raw json.RawMessage) string {
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return "-"
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	v, err := specJSON(raw, false)
	if err != nil {
		return "-"
	}
	return v
}
func specIndent(text string) string {
	var out strings.Builder
	for _, line := range strings.Split(text, "\n") {
		fmt.Fprintf(&out, "  %s\n", line)
	}
	return out.String()
}

// RenderSpecMutation formats a validated gateway response without reconstructing
// its data or provenance, preserving integer precision and actual fields.
func RenderSpecMutation(action string, raw json.RawMessage) (string, error) {
	var envelope struct {
		Data       json.RawMessage            `json:"data"`
		Provenance map[string]json.RawMessage `json:"provenance"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return "", err
	}
	if len(envelope.Data) == 0 || envelope.Provenance == nil {
		return "", fmt.Errorf("invalid spec response")
	}
	var out strings.Builder
	fmt.Fprintf(&out, "%s\n", action)
	artifactProvenanceText(&out, envelope.Provenance)
	data, err := specJSON(envelope.Data, true)
	if err != nil {
		return "", err
	}
	out.WriteString("data:\n")
	out.WriteString(specIndent(data))
	return out.String(), nil
}

func artifactProvenanceText(out *strings.Builder, p map[string]json.RawMessage) {
	out.WriteString("provenance:\n")
	for _, name := range []string{"idempotency_key", "request_id", "created_at", "replay", "workflow_run_id", "actor", "authorization", "generated_resources"} {
		fmt.Fprintf(out, "  %s: %s\n", name, specValue(p[name]))
	}
	var warnings []string
	if json.Unmarshal(p["warnings"], &warnings) == nil && len(warnings) > 0 {
		fmt.Fprintf(out, "  warnings: %s\n", strings.Join(warnings, ", "))
	}
}

// RenderSpecRead formats a validated manifest or item response.
func RenderSpecRead(label string, raw json.RawMessage) (string, error) {
	var envelope struct {
		Data  json.RawMessage `json:"data"`
		Chunk json.RawMessage `json:"chunking_status"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return "", err
	}
	if len(envelope.Data) == 0 {
		return "", fmt.Errorf("invalid spec response")
	}
	var out strings.Builder
	fmt.Fprintf(&out, "%s:\n", label)
	if err := artifactChunkText(&out, envelope.Chunk); err != nil {
		return "", err
	}
	data, err := specJSON(envelope.Data, true)
	if err != nil {
		return "", err
	}
	out.WriteString(specIndent(data))
	return out.String(), nil
}

func artifactChunkText(out *strings.Builder, raw json.RawMessage) error {
	if len(raw) > 0 && !bytes.Equal(raw, []byte("null")) {
		var chunk struct {
			Status     string   `json:"status"`
			Current    int      `json:"current_chunk_count"`
			Stale      int      `json:"stale_chunk_count"`
			Superseded int      `json:"superseded_chunk_count"`
			Failed     []string `json:"failed_addresses"`
		}
		if err := json.Unmarshal(raw, &chunk); err != nil {
			return err
		}
		fmt.Fprintf(out, "chunking_status: status=%s current=%d stale=%d superseded=%d failed=%d\n", chunk.Status, chunk.Current, chunk.Stale, chunk.Superseded, len(chunk.Failed))
		if len(chunk.Failed) > 0 {
			fmt.Fprintf(out, "failed_addresses: %s\n", strings.Join(chunk.Failed, ", "))
		}
	}
	return nil
}
