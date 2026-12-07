package memory

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
)

func TestProjectLegacyOKFEnvelopePreservesSourceHashAndUnknownFields(t *testing.T) {
	snapshot, err := ParseLegacySnapshot([]byte(pinnedLegacySnapshot), pinnedLegacyHash)
	if err != nil {
		t.Fatal(err)
	}
	source, err := LegacySnapshotEnvelope(snapshot, 4)
	if err != nil {
		t.Fatal(err)
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(source, &envelope); err != nil {
		t.Fatal(err)
	}
	const future = `{"exact":9007199254740993}`
	envelope["future-envelope-field"] = json.RawMessage(future)
	source, err = json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}

	projected, err := ProjectLegacyOKFEnvelope(source, "stable-project")
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(projected, &got); err != nil {
		t.Fatal(err)
	}
	if string(got["semantic_hash"]) != string(envelope["semantic_hash"]) || string(got["future-envelope-field"]) != future {
		t.Fatalf("projection changed source hash or unknown envelope field: %s", projected)
	}
	var document string
	if err := json.Unmarshal(got["document"], &document); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"project: stable-project", "scope: project", "x-agent-memory-derived:", "by: agent-memory/enrich@1"} {
		if !strings.Contains(document, want) {
			t.Errorf("projected document missing %q:\n%s", want, document)
		}
	}
	if strings.Contains(document, "project: __global__") {
		t.Fatalf("source global project was not remapped:\n%s", document)
	}
	concept, err := semanticParseConcept(document)
	if err != nil {
		t.Fatal(err)
	}
	metadata := concept.fields["x-agent-memory"].(map[string]any)
	if metadata["scope"] != "project" || metadata["project"] != "stable-project" {
		t.Fatalf("projected identity metadata=%#v", metadata)
	}
}

func TestProjectLegacyOKFEnvelopeRemapsProjectAndUnscopedSources(t *testing.T) {
	projectSource := strings.ReplaceAll(pinnedLegacySnapshot, `"__global__"`, `"old-project"`)
	projectSource = strings.Replace(projectSource, `"scope":"global"`, `"scope":"project"`, 1)
	projectSnapshot, err := parseLegacySnapshotFixture(t, projectSource)
	if err != nil {
		t.Fatal(err)
	}
	projectEnvelope, err := LegacySnapshotEnvelope(projectSnapshot, 2)
	if err != nil {
		t.Fatal(err)
	}
	for _, destination := range []string{"new-project", GlobalScopeIdent} {
		projected, err := ProjectLegacyOKFEnvelope(projectEnvelope, destination)
		if err != nil {
			t.Fatalf("project %q: %v", destination, err)
		}
		assertProjectedScope(t, projected, destination)
	}

	unscopedSource := strings.ReplaceAll(pinnedLegacySnapshot, `"project":"__global__"`, `"project":null`)
	unscopedSource = strings.Replace(unscopedSource, `"scope":"global"`, `"scope":"unscoped"`, 1)
	unscopedSnapshot, err := parseLegacySnapshotFixture(t, unscopedSource)
	if err != nil {
		t.Fatal(err)
	}
	unscopedEnvelope, err := LegacySnapshotEnvelope(unscopedSnapshot, 1)
	if err != nil {
		t.Fatal(err)
	}
	projected, err := ProjectLegacyOKFEnvelope(unscopedEnvelope, "new-project")
	if err != nil {
		t.Fatal(err)
	}
	assertProjectedScope(t, projected, "new-project")
}

func TestProjectLegacyOKFEnvelopeRejectsNoncanonicalTargetAndInvalidSource(t *testing.T) {
	snapshot, err := ParseLegacySnapshot([]byte(pinnedLegacySnapshot), pinnedLegacyHash)
	if err != nil {
		t.Fatal(err)
	}
	source, err := LegacySnapshotEnvelope(snapshot, 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, project := range []string{"", "New Project"} {
		if _, err := ProjectLegacyOKFEnvelope(source, project); err == nil {
			t.Errorf("accepted target project %q", project)
		}
	}
	if _, err := ProjectLegacyOKFEnvelope(json.RawMessage(`{"format":"wrong"}`), "project"); err == nil {
		t.Fatal("accepted malformed source envelope")
	}
}

func parseLegacySnapshotFixture(t *testing.T, raw string) (*LegacySnapshot, error) {
	t.Helper()
	sum := sha256.Sum256([]byte(raw))
	return ParseLegacySnapshot([]byte(raw), hex.EncodeToString(sum[:]))
}

func assertProjectedScope(t *testing.T, raw json.RawMessage, target string) {
	t.Helper()
	var envelope struct {
		Document string `json:"document"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatal(err)
	}
	concept, err := semanticParseConcept(envelope.Document)
	if err != nil {
		t.Fatal(err)
	}
	metadata := concept.fields["x-agent-memory"].(map[string]any)
	wantProject, wantScope := any(target), "project"
	if target == GlobalScopeIdent {
		wantProject, wantScope = GlobalScopeIdent, "global"
	}
	if metadata["project"] != wantProject || metadata["scope"] != wantScope {
		t.Fatalf("target %q projected metadata=%#v", target, metadata)
	}
}
