package memory

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
)

func TestLegacySnapshotEnvelopePreservesFullCurrentOKFProjection(t *testing.T) {
	const id = "a36b4afa-be55-4436-8449-a9bb94df2372"
	raw := `{"body":"body λ\n","content_raw":"original","tags":["one","two"],"project":"fixture-project","agent":"agent:writer","source_file":"notes.md","memory_type":"user","superseded_by":"replacement-id","condenser_version":"v1","okf":{"type":"Reference","title":"Title","description":"Description","resource":"resource:one","status":"deprecated","stale_after":"2027-01-01","generated_by":"agent:generator","generated_at":"2026-12-01T00:00:00Z","extensions":{"extensions":{"x-custom":{"exact":9007199254740993},"x-gateway-envelope":{"future":{"large":9007199254740993}}},"usage_window":{"from":"2026-01-01","to":"2026-12-31"},"runtime":"go1.25","parameters":[{"name":"limit","type":"integer","required":true}],"computation":"sum","executor":{"resource":"tool:sum","receipt":["receipt:one"]},"attester":{"resource":"human:owner"},"generated_extensions":{"x-generator":{"version":2}},"agent_extensions":{"x-agent":{"source":"legacy"}}},"x-agent-memory":{"id":"` + id + `","memory_type":"user","project":"fixture-project","scope":"project"}},"sources":[{"source_key":"source-0","ordinal":0,"resource":"https://example.test/source","title":"Source title","author":"Author","usage_count":7,"usage_window_from":"2026-01-01","usage_window_to":"2026-02-01","last_modified":"2026-02-02","metadata":{"x-source":{"n":9007199254740993}}}],"verifications":[{"actor":"human:owner","verified_at":"2026-02-03T00:00:00Z","verification_kind":"review","metadata":{"x-verified":{"ok":true}}}],"relationships":[{"dst_memory_id":null,"dst_ref":"memory://project/other","relation":"derived_from","confidence":"asserted","producer":"curated","ordinal":0,"metadata":{"x-edge":{"value":9007199254740993}}}]}`
	sum := sha256.Sum256([]byte(raw))
	snapshot, err := ParseLegacySnapshot([]byte(raw), hex.EncodeToString(sum[:]))
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := LegacySnapshotEnvelope(snapshot, 7)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Version      int             `json:"version"`
		Format       string          `json:"format"`
		Revision     int             `json:"revision"`
		SemanticHash string          `json:"semantic_hash"`
		Document     string          `json:"document"`
		Future       json.RawMessage `json:"future"`
	}
	if err := json.Unmarshal(envelope, &got); err != nil {
		t.Fatal(err)
	}
	if got.Version != 1 || got.Format != "okf-markdown" || got.Revision != 7 || got.SemanticHash != hex.EncodeToString(sum[:]) {
		t.Fatalf("envelope header=%+v", got)
	}
	if string(got.Future) != `{"large":9007199254740993}` {
		t.Fatalf("flattened gateway extension=%s", got.Future)
	}
	for _, want := range []string{
		"type: Reference\n", "status: deprecated\n", "stale_after: '2027-01-01'\n",
		"generated:\n  by: agent:generator\n  at: '2026-12-01T00:00:00Z'\n  x-generator:\n    version: 2\n",
		"runtime: go1.25\n", "computation: sum\n", "x-custom:\n  exact: 9007199254740993\n",
		"usage_window:\n  from: '2026-01-01'\n  to: '2026-12-31'\n",
		"  edges:\n  - target: memory://project/other\n    relation: derived_from\n    confidence: asserted\n    x-agent-memory-producer: curated\n    x-edge:\n      value: 9007199254740993\n",
		"x-agent:\n    source: legacy\n", "x-gateway-envelope:\n  future:\n    large: 9007199254740993\n",
		"body λ\n",
	} {
		if !strings.Contains(got.Document, want) {
			t.Errorf("document missing %q:\n%s", want, got.Document)
		}
	}
	concept, err := semanticParseConcept(got.Document)
	if err != nil {
		t.Fatal(err)
	}
	if concept.fields["status"] != "deprecated" || concept.fields["runtime"] != "go1.25" || concept.fields["computation"] != "sum" {
		t.Fatalf("projected semantic fields=%#v", concept.fields)
	}
}

func TestLegacySnapshotEnvelopeRejectsInvalidIdentityScopeAndRevision(t *testing.T) {
	const id = "a36b4afa-be55-4436-8449-a9bb94df2372"
	base := `{"body":"body","content_raw":null,"tags":[],"project":"fixture-project","agent":null,"source_file":null,"memory_type":"user","superseded_by":null,"condenser_version":null,"okf":{"type":"Agent Memory/user","title":null,"description":null,"resource":null,"status":"stable","stale_after":null,"generated_by":null,"generated_at":null,"extensions":{},"x-agent-memory":{"id":"` + id + `","memory_type":"user","project":"fixture-project","scope":"project"}},"sources":[],"verifications":[],"relationships":[]}`
	makeSnapshot := func(t *testing.T, raw string) *LegacySnapshot {
		t.Helper()
		sum := sha256.Sum256([]byte(raw))
		snapshot, err := ParseLegacySnapshot([]byte(raw), hex.EncodeToString(sum[:]))
		if err != nil {
			t.Fatal(err)
		}
		return snapshot
	}
	badID := strings.Replace(base, id, "not-a-uuid", 1)
	badScope := strings.Replace(base, `"scope":"project"`, `"scope":"global"`, 1)
	badProject := strings.Replace(base, `"project":"fixture-project","scope":"project"`, `"project":"other","scope":"project"`, 1)
	tests := []struct {
		name     string
		snapshot string
		revision int64
	}{
		{name: "zero semantic revision", snapshot: base},
		{name: "invalid legacy ID", snapshot: badID, revision: 1},
		{name: "inconsistent scope", snapshot: badScope, revision: 1},
		{name: "disagreeing project identities", snapshot: badProject, revision: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := LegacySnapshotEnvelope(makeSnapshot(t, tt.snapshot), tt.revision); err == nil {
				t.Errorf("LegacySnapshotEnvelope revision %d\n Recv: <nil>\n Want: validation error", tt.revision)
			}
		})
	}
}

func TestLegacySnapshotEnvelopeGlobalAndUnscopedMetadata(t *testing.T) {
	global, err := ParseLegacySnapshot([]byte(pinnedLegacySnapshot), pinnedLegacyHash)
	if err != nil {
		t.Fatal(err)
	}
	globalEnvelope, err := LegacySnapshotEnvelope(global, 3)
	if err != nil {
		t.Fatal(err)
	}
	var globalDocument struct {
		Document string `json:"document"`
	}
	if err := json.Unmarshal(globalEnvelope, &globalDocument); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(globalDocument.Document, "scope: global") || !strings.Contains(globalDocument.Document, "project: __global__") {
		t.Fatalf("global scope metadata missing: %s", globalEnvelope)
	}

	unscopedRaw := strings.ReplaceAll(pinnedLegacySnapshot, `"project":"__global__"`, `"project":null`)
	unscopedRaw = strings.Replace(unscopedRaw, `"scope":"global"`, `"scope":"unscoped"`, 1)
	sum := sha256.Sum256([]byte(unscopedRaw))
	unscoped, err := ParseLegacySnapshot([]byte(unscopedRaw), hex.EncodeToString(sum[:]))
	if err != nil {
		t.Fatal(err)
	}
	unscopedEnvelope, err := LegacySnapshotEnvelope(unscoped, 1)
	if err != nil {
		t.Fatal(err)
	}
	var unscopedDocument struct {
		Document string `json:"document"`
	}
	if err := json.Unmarshal(unscopedEnvelope, &unscopedDocument); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(unscopedDocument.Document, "scope: unscoped") || strings.Contains(unscopedDocument.Document, "project:") {
		t.Fatalf("unscoped metadata incorrect: %s", unscopedEnvelope)
	}
}
