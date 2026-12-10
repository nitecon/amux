package memory

import (
	"encoding/json"
	"fmt"
	"reflect"

	projectid "github.com/nitecon/amux/identity/project"
)

// ProjectLegacyOKFEnvelope projects a verified source envelope into the
// explicitly selected gateway project. Only OKF scope identity is changed;
// the source snapshot semantic hash and all other envelope fields are retained.
func ProjectLegacyOKFEnvelope(source json.RawMessage, destinationProject string) (json.RawMessage, error) {
	if len(source) == 0 || len(source) > OKFMaxEnvelopeBytes {
		return nil, fmt.Errorf("legacy OKF envelope is missing or exceeds the byte limit")
	}
	envelope := make(map[string]json.RawMessage)
	if err := json.Unmarshal(source, &envelope); err != nil || envelope == nil {
		return nil, fmt.Errorf("legacy OKF envelope must be an object")
	}
	semanticHash, err := legacyString(envelope["semantic_hash"], "OKF semantic_hash")
	if err != nil || !validMemoryHash(semanticHash) {
		return nil, fmt.Errorf("legacy OKF envelope has an invalid semantic hash")
	}
	if err := validateGatewayMemoryOKF(PushItem{OKF: source, ConceptHash: &semanticHash}); err != nil {
		return nil, fmt.Errorf("invalid source OKF envelope: %w", err)
	}
	var document string
	if err := json.Unmarshal(envelope["document"], &document); err != nil {
		return nil, fmt.Errorf("legacy OKF document must be a string")
	}
	concept, err := semanticParseConcept(document)
	if err != nil {
		return nil, fmt.Errorf("parse source OKF document: %w", err)
	}
	metadata, ok := concept.fields["x-agent-memory"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("source OKF document has no x-agent-memory identity")
	}
	id, ok := metadata["id"].(string)
	if !ok || ValidateRecordID(id) != nil {
		return nil, fmt.Errorf("source OKF document has an invalid identity")
	}
	revision, ok := legacyOKFSemanticRevision(metadata["revision"])
	if !ok {
		return nil, fmt.Errorf("source OKF document has an invalid semantic revision")
	}
	memoryType, ok := metadata["memory_type"].(string)
	if !ok || memoryType == "" {
		return nil, fmt.Errorf("source OKF document has no memory type")
	}

	scope, projectIdent, metadataProject := "project", "", any(destinationProject)
	if destinationProject == GlobalScopeIdent {
		scope, metadataProject = "global", GlobalScopeIdent
	} else {
		projectIdent = projectid.NormalizeIdent(destinationProject)
		if destinationProject == "" || destinationProject != projectIdent || projectIdent == GlobalScopeIdent {
			return nil, fmt.Errorf("destination must be a normalized gateway project or global scope")
		}
	}
	expected := cloneSemanticValue(concept.fields).(map[string]any)
	expectedMetadata := cloneSemanticValue(metadata).(map[string]any)
	expectedMetadata["scope"] = scope
	expectedMetadata["project"] = metadataProject
	expected["x-agent-memory"] = expectedMetadata
	updatedDocument, err := RenderNormalizedOKFDocument(document, OKFRenderContext{
		ID: id, Revision: revision, MemoryType: memoryType,
		Scope: scope, ProjectIdent: projectIdent,
	})
	if err != nil {
		return nil, fmt.Errorf("render destination-scoped OKF document: %w", err)
	}
	updated, err := semanticParseConcept(updatedDocument)
	if err != nil {
		return nil, fmt.Errorf("validate destination-scoped OKF document: %w", err)
	}
	if !reflect.DeepEqual(expected, updated.fields) {
		return nil, fmt.Errorf("destination scope projection changed unrelated OKF semantics")
	}
	envelope["document"], err = json.Marshal(updatedDocument)
	if err != nil {
		return nil, fmt.Errorf("serialize destination-scoped OKF document: %w", err)
	}
	projected, err := json.Marshal(envelope)
	if err != nil {
		return nil, fmt.Errorf("serialize destination-scoped OKF envelope: %w", err)
	}
	if err := validateGatewayMemoryOKF(PushItem{OKF: projected, ConceptHash: &semanticHash}); err != nil {
		return nil, fmt.Errorf("validate destination-scoped OKF envelope: %w", err)
	}
	return projected, nil
}

func legacyOKFSemanticRevision(value any) (int64, bool) {
	switch revision := value.(type) {
	case int64:
		return revision, revision > 0
	case uint64:
		if revision > uint64(^uint64(0)>>1) {
			return 0, false
		}
		return int64(revision), revision > 0
	default:
		return 0, false
	}
}

func cloneSemanticValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		copy := make(map[string]any, len(typed))
		for key, child := range typed {
			copy[key] = cloneSemanticValue(child)
		}
		return copy
	case []any:
		copy := make([]any, len(typed))
		for i, child := range typed {
			copy[i] = cloneSemanticValue(child)
		}
		return copy
	default:
		return value
	}
}
