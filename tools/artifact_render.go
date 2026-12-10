// Artifact presentation is adapted from agent-tools v2.0.0 (Apache-2.0).
package tools

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

type artifactObject map[string]json.RawMessage

func artifactField(o artifactObject, k string) string { return specValue(o[k]) }
func artifactHas(o artifactObject, k string) bool {
	raw := bytes.TrimSpace(o[k])
	return len(raw) != 0 && !bytes.Equal(raw, []byte("null"))
}
func artifactLines(b *strings.Builder, pad, text string) {
	for _, line := range markdownLines(text) {
		fmt.Fprintf(b, "%s%s\n", pad, line)
	}
}
func artifactSummary(b *strings.Builder, o artifactObject, pad string) {
	fmt.Fprintf(b, "%s[%s] %s\n", pad, artifactField(o, "artifact_id"), artifactField(o, "title"))
	for _, k := range []string{"project_ident", "kind"} {
		fmt.Fprintf(b, "%s%s: %s\n", pad, k, artifactField(o, k))
	}
	if artifactHas(o, "subkind") {
		fmt.Fprintf(b, "%ssubkind: %s\n", pad, artifactField(o, "subkind"))
	}
	fmt.Fprintf(b, "%sstate: lifecycle=%s review=%s implementation=%s\n", pad, artifactField(o, "lifecycle_state"), artifactField(o, "review_state"), artifactField(o, "implementation_state"))
	for _, k := range []string{"current_version_id", "accepted_version_id", "created_by_actor_id", "created_at", "updated_at"} {
		fmt.Fprintf(b, "%s%s: %s\n", pad, k, artifactField(o, k))
	}
	var labels []string
	_ = json.Unmarshal(o["labels"], &labels)
	if len(labels) > 0 {
		fmt.Fprintf(b, "%slabels: %s\n", pad, strings.Join(labels, ", "))
	}
}
func artifactVersion(b *strings.Builder, o artifactObject, pad string, body bool) error {
	fmt.Fprintf(b, "%s[%s]\n", pad, artifactField(o, "artifact_version_id"))
	for _, k := range []string{"artifact_id", "version_state", "body_format"} {
		fmt.Fprintf(b, "%s%s: %s\n", pad, k, artifactField(o, k))
	}
	if artifactHas(o, "version_label") {
		fmt.Fprintf(b, "%sversion_label: %s\n", pad, artifactField(o, "version_label"))
	}
	for _, k := range []string{"parent_version_id", "source_format", "created_by_actor_id", "created_via_workflow_run_id", "idempotency_key", "body_purged_at", "created_at"} {
		fmt.Fprintf(b, "%s%s: %s\n", pad, k, artifactField(o, k))
	}
	var chunks strings.Builder
	if err := artifactChunkText(&chunks, o["chunking_status"]); err != nil {
		return err
	}
	if chunks.Len() > 0 {
		artifactLines(b, pad, chunks.String())
	}
	if body {
		if v := o["structured_payload"]; len(v) > 0 && string(v) != "null" {
			pretty, err := specJSON(v, true)
			if err != nil {
				return err
			}
			fmt.Fprintf(b, "%sstructured_payload:\n", pad)
			artifactLines(b, pad+"  ", pretty)
		}
		if artifactHas(o, "body") {
			fmt.Fprintf(b, "%sbody:\n", pad)
			artifactLines(b, pad+"  ", artifactField(o, "body"))
		}
	}
	return nil
}
func artifactComment(b *strings.Builder, o artifactObject, pad string) {
	fmt.Fprintf(b, "%s[%s] %s\n%starget: %s %s\n", pad, artifactField(o, "comment_id"), artifactField(o, "state"), pad, artifactField(o, "target_kind"), artifactField(o, "target_id"))
	if artifactHas(o, "child_address") {
		fmt.Fprintf(b, "%schild_address: %s\n", pad, artifactField(o, "child_address"))
	}
	for _, k := range []string{"parent_comment_id", "actor_id", "resolved_by_actor_id", "resolved_by_workflow_run_id", "resolved_at", "idempotency_key", "created_at", "updated_at"} {
		fmt.Fprintf(b, "%s%s: %s\n", pad, k, artifactField(o, k))
	}
	if artifactHas(o, "resolution_note") {
		fmt.Fprintf(b, "%sresolution_note:\n", pad)
		artifactLines(b, pad+"  ", artifactField(o, "resolution_note"))
	}
	fmt.Fprintf(b, "%sbody:\n", pad)
	artifactLines(b, pad+"  ", artifactField(o, "body"))
}

// RenderArtifact formats validated original gateway envelopes, retaining provenance.
func RenderArtifact(kind, project, id string, raw json.RawMessage) (string, error) {
	var e struct {
		Data       json.RawMessage            `json:"data"`
		Chunk      json.RawMessage            `json:"chunking_status"`
		Provenance map[string]json.RawMessage `json:"provenance"`
	}
	if err := json.Unmarshal(raw, &e); err != nil {
		return "", err
	}
	var b strings.Builder
	switch kind {
	case "list", "versions", "comments":
		var rows []artifactObject
		if err := json.Unmarshal(e.Data, &rows); err != nil {
			return "", err
		}
		switch kind {
		case "list":
			fmt.Fprintf(&b, "Artifacts for project %s\n", project)
		case "versions":
			fmt.Fprintf(&b, "Versions for artifact %s\n", id)
		case "comments":
			fmt.Fprintf(&b, "Comments for artifact %s\n", id)
		}
		if len(rows) == 0 {
			b.WriteString("(none)\n")
		}
		for _, v := range rows {
			switch kind {
			case "list":
				artifactSummary(&b, v, "  ")
			case "versions":
				if err := artifactVersion(&b, v, "  ", false); err != nil {
					return "", err
				}
			case "comments":
				artifactComment(&b, v, "  ")
			}
		}
		if err := artifactChunkText(&b, e.Chunk); err != nil {
			return "", err
		}
	case "get":
		var d struct {
			Artifact artifactObject `json:"artifact"`
			Current  artifactObject `json:"current_version"`
			Accepted artifactObject `json:"accepted_version"`
		}
		if err := json.Unmarshal(e.Data, &d); err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "[%s] %s\n", artifactField(d.Artifact, "artifact_id"), artifactField(d.Artifact, "title"))
		artifactSummary(&b, d.Artifact, "")
		if err := artifactChunkText(&b, e.Chunk); err != nil {
			return "", err
		}
		if d.Current != nil {
			b.WriteString("\ncurrent_version:\n")
			if err := artifactVersion(&b, d.Current, "  ", true); err != nil {
				return "", err
			}
		}
		if d.Accepted != nil && (!artifactHas(d.Artifact, "current_version_id") || artifactField(d.Accepted, "artifact_version_id") != artifactField(d.Artifact, "current_version_id")) {
			b.WriteString("\naccepted_version:\n")
			if err := artifactVersion(&b, d.Accepted, "  ", true); err != nil {
				return "", err
			}
		}
	case "diff":
		var d artifactObject
		if err := json.Unmarshal(e.Data, &d); err != nil {
			return "", err
		}
		from := artifactField(d, "from_version_id")
		if !artifactHas(d, "from_version_id") {
			from = "(none)"
		}
		fmt.Fprintf(&b, "Artifact diff for %s\nfrom_version_id: %s\nto_version_id: %s\nformat: %s\nbyte_delta: %s\n", id, from, artifactField(d, "to_version_id"), artifactField(d, "format"), artifactField(d, "byte_delta"))
		chunk := d["chunking_status"]
		if len(chunk) == 0 || string(chunk) == "null" {
			chunk = e.Chunk
		}
		if err := artifactChunkText(&b, chunk); err != nil {
			return "", err
		}
		b.WriteByte('\n')
		diff := artifactField(d, "diff")
		b.WriteString(diff)
		if !strings.HasSuffix(diff, "\n") {
			b.WriteByte('\n')
		}
	case "added", "resolved", "reopened":
		var d artifactObject
		if err := json.Unmarshal(e.Data, &d); err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "%s artifact comment [%s]\nartifact_id: %s\ntarget: %s %s\nstate: %s\n", kind, artifactField(d, "comment_id"), artifactField(d, "artifact_id"), artifactField(d, "target_kind"), artifactField(d, "target_id"), artifactField(d, "state"))
		artifactProvenanceText(&b, e.Provenance)
	default:
		return "", fmt.Errorf("unknown artifact output")
	}
	return b.String(), nil
}
