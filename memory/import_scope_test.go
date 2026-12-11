package memory

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nitecon/amux/storage"
)

func TestVerifiedCurrentSnapshotScopeProjectionParity(t *testing.T) {
	projectSource := strings.ReplaceAll(pinnedLegacySnapshot, `"__global__"`, `"alpha"`)
	projectSource = strings.Replace(projectSource, `"scope":"global"`, `"scope":"project"`, 1)
	unscopedSource := strings.ReplaceAll(pinnedLegacySnapshot, `"project":"__global__"`, `"project":null`)
	unscopedSource = strings.Replace(unscopedSource, `"scope":"global"`, `"scope":"unscoped"`, 1)
	for _, tc := range []struct {
		name, raw, destination string
		same                   bool
	}{
		{"project", projectSource, "alpha", true},
		{"global", pinnedLegacySnapshot, GlobalScopeIdent, true},
		{"renamed", projectSource, "beta", false},
		{"unscoped", unscopedSource, "alpha", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapshot, err := parseLegacySnapshotFixture(t, tc.raw)
			if err != nil {
				t.Fatal(err)
			}
			source, err := LegacySnapshotEnvelope(snapshot, 3)
			if err != nil {
				t.Fatal(err)
			}
			projected, err := ProjectLegacyOKFEnvelope(source, tc.destination)
			if err != nil {
				t.Fatal(err)
			}
			if tc.same && !bytes.Equal(source, projected) {
				t.Fatal("unchanged scope is not byte-identical")
			}
			if !tc.same && bytes.Equal(source, projected) {
				t.Fatal("changed scope did not project")
			}
			sum := sha256.Sum256([]byte(tc.raw))
			state := currentSnapshot{SourceID: "a36b4afa-be55-4436-8449-a9bb94df2372", SnapshotJSON: tc.raw, SemanticHash: hex.EncodeToString(sum[:]), SemanticRevision: 3}
			record := storage.GatewayMemory{ID: state.SourceID, ProjectIdent: tc.destination, ServerRevision: 1, Content: "Fixture beta", MemoryType: "user", ContentHash: memoryHash("Fixture beta"), ConceptHash: &state.SemanticHash, OKF: projected}
			if _, err := verifiedCurrentSnapshot(record, tc.destination, state); err != nil {
				t.Fatal(err)
			}
			bad := state
			bad.SnapshotJSON = strings.Replace(tc.raw, "Fixture beta", "corrupt body", 1)
			if _, err := verifiedCurrentSnapshot(record, tc.destination, bad); err == nil {
				t.Fatal("corrupt source accepted")
			}
			bad = state
			bad.SourceID = "not-an-id"
			if _, err := verifiedCurrentSnapshot(record, tc.destination, bad); err == nil {
				t.Fatal("corrupt identity accepted")
			}
			badRecord := record
			badRecord.OKF = []byte(`{"corrupt":true}`)
			if _, err := verifiedCurrentSnapshot(badRecord, tc.destination, state); err == nil {
				t.Fatal("corrupt current OKF accepted")
			}
			badRecord = record
			badRecord.Tags = []string{"changed"}
			if _, err := verifiedCurrentSnapshot(badRecord, tc.destination, state); err == nil {
				t.Fatal("mismatched current tags accepted")
			}
			badRecord = record
			badRecord.Content = "changed"
			badRecord.ContentHash = memoryHash(badRecord.Content)
			if _, err := verifiedCurrentSnapshot(badRecord, tc.destination, state); err == nil {
				t.Fatal("mismatched current body accepted")
			}
		})
	}
	for _, project := range []string{"", "New Project"} {
		snapshot, err := parseLegacySnapshotFixture(t, pinnedLegacySnapshot)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256([]byte(pinnedLegacySnapshot))
		hash := hex.EncodeToString(sum[:])
		state := currentSnapshot{SourceID: "a36b4afa-be55-4436-8449-a9bb94df2372", SnapshotJSON: string(snapshot.Raw), SemanticHash: hash, SemanticRevision: 3}
		source, err := LegacySnapshotEnvelope(snapshot, 3)
		if err != nil {
			t.Fatal(err)
		}
		record := storage.GatewayMemory{ID: state.SourceID, ProjectIdent: project, ServerRevision: 1, Content: "Fixture beta", MemoryType: "user", ContentHash: memoryHash("Fixture beta"), ConceptHash: &hash, OKF: source}
		if _, err := verifiedCurrentSnapshot(record, project, state); err == nil {
			t.Fatalf("accepted invalid destination %q", project)
		}
	}
}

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
