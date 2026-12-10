package memory

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
)

// LegacySnapshotEnvelope projects a verified legacy semantic snapshot into
// the gateway's normalized OKF envelope. semanticRevision is the source
// concept revision, not a gateway server revision. The envelope hash is the
// SHA-256 of the exact source snapshot bytes.
func LegacySnapshotEnvelope(snapshot *LegacySnapshot, semanticRevision int64) (json.RawMessage, error) {
	if snapshot == nil || semanticRevision <= 0 {
		return nil, fmt.Errorf("legacy OKF projection requires a snapshot and positive semantic revision")
	}
	sum := sha256.Sum256(snapshot.Raw)
	verified, err := ParseLegacySnapshot(snapshot.Raw, hex.EncodeToString(sum[:]))
	if err != nil {
		return nil, fmt.Errorf("verify legacy snapshot for OKF projection: %w", err)
	}
	fields := verified.Fields
	okf, err := legacyJSONObject(fields["okf"], "okf")
	if err != nil {
		return nil, err
	}
	metadata, err := legacyJSONObject(okf["x-agent-memory"], "okf.x-agent-memory")
	if err != nil {
		return nil, err
	}
	id, err := legacyString(metadata["id"], "okf.x-agent-memory.id")
	if err != nil || ValidateRecordID(id) != nil {
		return nil, fmt.Errorf("legacy OKF projection requires a canonical record ID")
	}
	memoryType, err := legacyString(fields["memory_type"], "memory_type")
	if err != nil {
		return nil, err
	}
	metadataType, err := legacyString(metadata["memory_type"], "okf.x-agent-memory.memory_type")
	if err != nil || metadataType != memoryType {
		return nil, fmt.Errorf("legacy OKF memory type fields disagree")
	}
	project, err := legacyOptionalString(fields["project"], "project")
	if err != nil {
		return nil, err
	}
	metadataProject, err := legacyOptionalString(metadata["project"], "okf.x-agent-memory.project")
	if err != nil || !sameOptionalString(project, metadataProject) {
		return nil, fmt.Errorf("legacy OKF project fields disagree")
	}
	scope, err := legacyString(metadata["scope"], "okf.x-agent-memory.scope")
	if err != nil || !validLegacyOKFScope(scope, project) {
		return nil, fmt.Errorf("legacy OKF scope and project are inconsistent")
	}
	body, err := legacyString(fields["body"], "body")
	if err != nil {
		return nil, err
	}

	conceptExtensions, generatedExtensions, agentExtensions, err := legacyConceptExtras(okf["extensions"])
	if err != nil {
		return nil, err
	}
	for key, value := range conceptExtensions {
		if _, exists := okf[key]; exists {
			return nil, fmt.Errorf("legacy OKF extension conflicts with field %q", key)
		}
		okf[key] = value
	}
	if raw, exists := okf["generated_by"]; exists && !legacyJSONNull(raw) {
		by, err := legacyString(raw, "okf.generated_by")
		if err != nil {
			return nil, fmt.Errorf("legacy OKF generated identity is invalid")
		}
		// A legacy store may retain a blank agent/generated_by. Its full
		// snapshot remains authoritative; a blank generated.by cannot be
		// represented in a valid projected OKF document.
		if strings.TrimSpace(by) != "" {
			generated := map[string]json.RawMessage{"by": mustJSONRaw(by)}
			if at, exists := okf["generated_at"]; exists && !legacyJSONNull(at) {
				generated["at"] = bytes.Clone(at)
			}
			if err := mergeRawObjects(generated, generatedExtensions); err != nil {
				return nil, fmt.Errorf("legacy generated extensions conflict: %w", err)
			}
			okf["generated"] = mustJSONRaw(generated)
		}
	}
	delete(okf, "generated_by")
	delete(okf, "generated_at")
	delete(okf, "extensions")
	if tags := fields["tags"]; len(tags) > 0 && !legacyJSONNull(tags) {
		var values []json.RawMessage
		if err := json.Unmarshal(tags, &values); err != nil {
			return nil, fmt.Errorf("legacy tags cannot be represented in OKF: %w", err)
		}
		for _, value := range values {
			if _, err := legacyString(value, "tag"); err != nil {
				return nil, err
			}
		}
		okf["tags"] = bytes.Clone(tags)
	}
	if err := legacyAddSources(okf, fields["sources"]); err != nil {
		return nil, err
	}
	if err := legacyAddVerifications(okf, fields["verifications"]); err != nil {
		return nil, err
	}
	if err := legacyAddRelationships(metadata, fields["relationships"]); err != nil {
		return nil, err
	}
	if err := mergeRawObjects(metadata, agentExtensions); err != nil {
		return nil, fmt.Errorf("legacy agent extensions conflict: %w", err)
	}
	metadata["id"] = mustJSONRaw(id)
	metadata["revision"] = mustJSONRaw(uint64(semanticRevision))
	metadata["memory_type"] = mustJSONRaw(memoryType)
	switch scope {
	case "project", "global":
		metadata["project"] = mustJSONRaw(project)
	case "unscoped":
		delete(metadata, "project")
	}
	metadata["scope"] = mustJSONRaw(scope)
	okf["x-agent-memory"] = mustJSONRaw(metadata)

	frontmatter, err := json.Marshal(okf)
	if err != nil {
		return nil, fmt.Errorf("serialize legacy OKF frontmatter: %w", err)
	}
	projectIdent := ""
	if scope == "project" && project != nil {
		projectIdent = *project
	}
	document, err := RenderNormalizedOKFDocument("---\n"+string(frontmatter)+"\n---\n"+body, OKFRenderContext{
		ID: id, Revision: semanticRevision, MemoryType: memoryType,
		Scope: scope, ProjectIdent: projectIdent,
	})
	if err != nil {
		return nil, fmt.Errorf("render legacy OKF document: %w", err)
	}

	envelope := map[string]json.RawMessage{
		"version":       mustJSONRaw(1),
		"format":        mustJSONRaw("okf-markdown"),
		"revision":      mustJSONRaw(uint64(semanticRevision)),
		"semantic_hash": mustJSONRaw(hex.EncodeToString(sum[:])),
		"document":      mustJSONRaw(document),
	}
	if raw, ok := legacyGatewayEnvelopeExtensions(conceptExtensions["x-gateway-envelope"]); ok {
		for key, value := range raw {
			if _, reserved := envelope[key]; reserved {
				return nil, fmt.Errorf("legacy gateway OKF extension conflicts with envelope field %q", key)
			}
			envelope[key] = value
		}
	}
	result, err := json.Marshal(envelope)
	if err != nil {
		return nil, fmt.Errorf("serialize legacy OKF envelope: %w", err)
	}
	conceptHash := hex.EncodeToString(sum[:])
	if err := validateGatewayMemoryOKF(PushItem{OKF: result, ConceptHash: &conceptHash}); err != nil {
		return nil, fmt.Errorf("validate projected legacy OKF envelope: %w", err)
	}
	return result, nil
}

func legacyJSONObject(raw json.RawMessage, field string) (map[string]json.RawMessage, error) {
	var object map[string]json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &object) != nil || object == nil {
		return nil, fmt.Errorf("legacy %s must be an object", field)
	}
	return object, nil
}

func legacyString(raw json.RawMessage, field string) (string, error) {
	var value string
	if len(raw) == 0 || json.Unmarshal(raw, &value) != nil {
		return "", fmt.Errorf("legacy %s must be a string", field)
	}
	return value, nil
}

func legacyOptionalString(raw json.RawMessage, field string) (*string, error) {
	if len(raw) == 0 || legacyJSONNull(raw) {
		return nil, nil
	}
	value, err := legacyString(raw, field)
	if err != nil {
		return nil, err
	}
	return &value, nil
}

func legacyJSONNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

func sameOptionalString(left, right *string) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return *left == *right
}

func validLegacyOKFScope(scope string, project *string) bool {
	switch scope {
	case "project":
		return project != nil && *project != "" && *project != GlobalScopeIdent
	case "global":
		return project != nil && *project == GlobalScopeIdent
	case "unscoped":
		return project == nil
	default:
		return false
	}
}

func legacyConceptExtras(raw json.RawMessage) (map[string]json.RawMessage, map[string]json.RawMessage, map[string]json.RawMessage, error) {
	concept, generated, agent := map[string]json.RawMessage{}, map[string]json.RawMessage{}, map[string]json.RawMessage{}
	if len(raw) == 0 || legacyJSONNull(raw) {
		return concept, generated, agent, nil
	}
	extras, err := legacyJSONObject(raw, "okf.extensions")
	if err != nil {
		// Pinned load_concept falls back to an extension map and then to empty
		// extensions when StoredConceptExtras cannot be decoded.
		return concept, generated, agent, nil
	}
	if nested, ok := extras["extensions"]; ok {
		concept, err = optionalLegacyRawObject(nested, "okf.extensions.extensions")
		if err != nil {
			return nil, nil, nil, err
		}
		generated, err = optionalLegacyRawObject(extras["generated_extensions"], "okf.extensions.generated_extensions")
		if err != nil {
			return nil, nil, nil, err
		}
		agent, err = optionalLegacyRawObject(extras["agent_extensions"], "okf.extensions.agent_extensions")
		if err != nil {
			return nil, nil, nil, err
		}
		for _, key := range []string{"usage_window", "runtime", "parameters", "computation", "executor", "attester"} {
			if value, exists := extras[key]; exists && !legacyJSONNull(value) {
				concept[key] = bytes.Clone(value)
			}
		}
		return concept, generated, agent, nil
	}
	// StoredConceptExtras JSON that is itself an extension object is the
	// pinned compatibility fallback for pre-structured metadata.
	return extras, generated, agent, nil
}

func optionalLegacyRawObject(raw json.RawMessage, field string) (map[string]json.RawMessage, error) {
	if len(raw) == 0 || legacyJSONNull(raw) {
		return map[string]json.RawMessage{}, nil
	}
	return legacyJSONObject(raw, field)
}

func mergeRawObjects(dst, src map[string]json.RawMessage) error {
	for key, value := range src {
		if _, exists := dst[key]; exists {
			return fmt.Errorf("extension key %q conflicts with a normalized field", key)
		}
		dst[key] = bytes.Clone(value)
	}
	return nil
}

func mustJSONRaw(value any) json.RawMessage {
	raw, _ := json.Marshal(value)
	return raw
}

func legacyAddSources(okf map[string]json.RawMessage, raw json.RawMessage) error {
	var sources []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &sources); err != nil {
		return fmt.Errorf("legacy sources cannot be represented in OKF: %w", err)
	}
	items := make([]map[string]json.RawMessage, 0, len(sources))
	for _, source := range sources {
		item := make(map[string]json.RawMessage)
		copyLegacyOptionalField(item, source, "source_key", "id")
		for _, key := range []string{"resource", "title", "author", "usage_count", "last_modified"} {
			copyLegacyOptionalField(item, source, key, key)
		}
		if from, ok := source["usage_window_from"]; ok && !legacyJSONNull(from) {
			to, exists := source["usage_window_to"]
			if !exists || legacyJSONNull(to) {
				return fmt.Errorf("legacy source usage window is incomplete")
			}
			item["usage_window"] = mustJSONRaw(map[string]json.RawMessage{"from": from, "to": to})
		} else if to, ok := source["usage_window_to"]; ok && !legacyJSONNull(to) {
			return fmt.Errorf("legacy source usage window is incomplete")
		}
		metadata, err := optionalLegacyRawObject(source["metadata"], "legacy source metadata")
		if err != nil {
			return err
		}
		if err := mergeRawObjects(item, metadata); err != nil {
			return fmt.Errorf("legacy source extensions conflict: %w", err)
		}
		items = append(items, item)
	}
	okf["sources"] = mustJSONRaw(items)
	return nil
}

func legacyAddVerifications(okf map[string]json.RawMessage, raw json.RawMessage) error {
	var verifications []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &verifications); err != nil {
		return fmt.Errorf("legacy verifications cannot be represented in OKF: %w", err)
	}
	items := make([]map[string]json.RawMessage, 0, len(verifications))
	for _, verification := range verifications {
		item := map[string]json.RawMessage{}
		for source, target := range map[string]string{"actor": "by", "verified_at": "at"} {
			copyLegacyOptionalField(item, verification, source, target)
		}
		metadata, err := optionalLegacyRawObject(verification["metadata"], "legacy verification metadata")
		if err != nil {
			return err
		}
		if err := mergeRawObjects(item, metadata); err != nil {
			return fmt.Errorf("legacy verification extensions conflict: %w", err)
		}
		items = append(items, item)
	}
	okf["verified"] = mustJSONRaw(items)
	return nil
}

func legacyAddRelationships(metadata map[string]json.RawMessage, raw json.RawMessage) error {
	var relationships []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &relationships); err != nil {
		return fmt.Errorf("legacy relationships cannot be represented in OKF: %w", err)
	}
	items := make([]map[string]json.RawMessage, 0, len(relationships))
	for _, relationship := range relationships {
		item := map[string]json.RawMessage{}
		for source, target := range map[string]string{"dst_ref": "target", "relation": "relation", "confidence": "confidence"} {
			copyLegacyOptionalField(item, relationship, source, target)
		}
		extra, err := optionalLegacyRawObject(relationship["metadata"], "legacy relationship metadata")
		if err != nil {
			return err
		}
		if err := mergeRawObjects(item, extra); err != nil {
			return fmt.Errorf("legacy relationship extensions conflict: %w", err)
		}
		producer, err := legacyString(relationship["producer"], "relationship producer")
		if err != nil {
			return err
		}
		item["x-agent-memory-producer"] = mustJSONRaw(producer)
		items = append(items, item)
	}
	metadata["edges"] = mustJSONRaw(items)
	return nil
}

func copyLegacyOptionalField(dst, src map[string]json.RawMessage, source, target string) {
	if raw, exists := src[source]; exists && !legacyJSONNull(raw) {
		dst[target] = bytes.Clone(raw)
	}
}

func legacyGatewayEnvelopeExtensions(raw json.RawMessage) (map[string]json.RawMessage, bool) {
	if len(raw) == 0 || legacyJSONNull(raw) {
		return nil, false
	}
	object, err := legacyJSONObject(raw, "x-gateway-envelope")
	return object, err == nil
}
