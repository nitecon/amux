package memory

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func planFixture(id string, project any) LegacyMemory {
	return LegacyMemory{Fields: map[string]any{
		"id": id, "project": project, "content": "Fixture beta", "memory_type": "user", "tags": `["z","a","z"]`,
		"created_at": "2024-01-02T03:04:05.123456Z", "updated_at": "2024-01-02T03:05:00Z", "access_count": int64(9007199254740993),
		"superseded_by": nil, "unknown_text": `{"large":9007199254740993}`, "unknown_blob": []byte{0, 1, 2},
	}}
}

func TestPlanLegacyMemoryRecordsCurrentSnapshotConversionHashes(t *testing.T) {
	path, id, _ := sparseCurrentSourceFixture(t)
	source, err := ReadLegacyMemory(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	converted := source.Memories[id]
	row := planFixture(id, GlobalScopeIdent)
	row.Fields["tags"] = nil
	row.Snapshot, row.CurrentRevision = converted.Snapshot, converted.CurrentRevision
	source.Memories[id] = row
	global := GlobalScopeIdent
	options := LegacyImportOptions{SourceNamespace: "fixture", Projects: []LegacyProjectMapping{{Source: &global, Destination: global}}}
	plan, err := PlanLegacyMemory(source, options)
	if err != nil {
		t.Fatal(err)
	}
	item := plan[0].Request.Memories[0]
	var metadata struct {
		Conversion map[string]string `json:"_amux_snapshot_conversion"`
	}
	if err := json.Unmarshal(item.SourceMetadata, &metadata); err != nil {
		t.Fatal(err)
	}
	if metadata.Conversion["source_sha256"] != row.Snapshot.OriginalHash || metadata.Conversion["effective_sha256"] != item.SemanticHash || item.SemanticHash == row.Snapshot.OriginalHash || item.SnapshotJSON != string(row.Snapshot.Raw) {
		t.Fatal("conversion did not distinguish source evidence from effective snapshot")
	}
	row.Snapshot.OriginalHash = strings.Repeat("f", 64)
	if _, err := PlanLegacyMemory(source, options); err == nil {
		t.Fatal("accepted altered original conversion hash")
	}
}

func TestPlanLegacyMemoryPreservesSourceTagOrderAgainstSortedSnapshot(t *testing.T) {
	id := "a36b4afa-be55-4436-8449-a9bb94df2372"
	global := GlobalScopeIdent
	raw := strings.Replace(pinnedLegacySnapshot, `"tags":null`, `"tags":["a","z"]`, 1)
	sum := sha256.Sum256([]byte(raw))
	parsed, err := ParseLegacySnapshot([]byte(raw), fmt.Sprintf("%x", sum))
	if err != nil {
		t.Fatal(err)
	}
	row := planFixture(id, global)
	row.Snapshot = parsed
	row.CurrentRevision = 1
	source := &LegacyMemorySource{SHA256: strings.Repeat("a", 64), Memories: map[string]LegacyMemory{id: row}}
	options := LegacyImportOptions{SourceNamespace: "fixture", Projects: []LegacyProjectMapping{{Source: &global, Destination: global}}}
	plan, err := PlanLegacyMemory(source, options)
	if err != nil {
		t.Fatal(err)
	}
	tags := plan[0].Request.Memories[0].Tags
	if len(tags) != 2 || tags[0] != "z" || tags[1] != "a" {
		t.Fatalf("tags=%v", tags)
	}
}

func TestPlanLegacyMemoryExplicitScopesAndLosslessMetadata(t *testing.T) {
	global := GlobalScopeIdent
	pathOne, pathTwo := "/one/app", "/two/app"
	id1, id2, id3, id4 := "a36b4afa-be55-4436-8449-a9bb94df2372", "b36b4afa-be55-4436-8449-a9bb94df2372", "c36b4afa-be55-4436-8449-a9bb94df2372", "d36b4afa-be55-4436-8449-a9bb94df2372"
	structured := planFixture(id1, global)
	structured.Fields["tags"] = nil
	parsed, err := ParseLegacySnapshot([]byte(pinnedLegacySnapshot), pinnedLegacyHash)
	if err != nil {
		t.Fatal(err)
	}
	structured.Snapshot, structured.CurrentRevision = parsed, 1
	source := &LegacyMemorySource{SHA256: strings.Repeat("a", 64), Memories: map[string]LegacyMemory{id1: structured, id2: planFixture(id2, nil), id3: planFixture(id3, pathOne), id4: planFixture(id4, pathTwo)}}
	options := LegacyImportOptions{SourceNamespace: "installation-one", Projects: []LegacyProjectMapping{{Source: &global, Destination: GlobalScopeIdent}, {Source: nil, Destination: "unscoped-destination"}, {Source: &pathOne, Destination: "repo-one"}, {Source: &pathTwo, Destination: "repo-two"}}, Records: map[string]LegacyGatewayMapping{id2: {GatewayID: "e36b4afa-be55-4436-8449-a9bb94df2372", BaseRevision: 7}}}
	plan, err := PlanLegacyMemory(source, options)
	if err != nil {
		t.Fatal(err)
	}
	again, err := PlanLegacyMemory(source, options)
	if err != nil {
		t.Fatal(err)
	}
	x, _ := json.Marshal(plan)
	y, _ := json.Marshal(again)
	if !bytes.Equal(x, y) {
		t.Fatal("plan order changed")
	}
	if len(plan) != 4 || plan[0].ProjectIdent != GlobalScopeIdent || plan[1].ProjectIdent != "repo-one" || plan[2].ProjectIdent != "repo-two" || plan[3].ProjectIdent != "unscoped-destination" {
		t.Fatalf("scopes=%+v", plan)
	}
	item := plan[0].Request.Memories[0]
	if item.SnapshotJSON != pinnedLegacySnapshot || item.SemanticHash != pinnedLegacyHash || item.SourceRevision != 1 || item.AccessCount == nil || *item.AccessCount != 9007199254740993 {
		t.Fatalf("structured item=%+v", item)
	}
	if !strings.Contains(string(item.SourceMetadata), `"unknown_text":"{\"large\":9007199254740993}"`) || !strings.Contains(string(item.SourceMetadata), `"unknown_blob":{"sqlite_blob_base64":"AAEC"}`) || !strings.Contains(string(item.SourceMetadata), `"superseded_by":null`) {
		t.Fatalf("source metadata=%s", item.SourceMetadata)
	}
	mapped := plan[3].Request.Memories[0]
	if mapped.GatewayID == nil || *mapped.GatewayID != options.Records[id2].GatewayID || mapped.BaseRevision == nil || *mapped.BaseRevision != 7 || mapped.CreatedAt == nil || *mapped.CreatedAt != 1704164645123 {
		t.Fatalf("explicit mapping=%+v", mapped)
	}
	if len(plan[1].Request.Memories) != 1 || len(plan[2].Request.Memories) != 1 || plan[1].Request.Memories[0].LegacyID == plan[2].Request.Memories[0].LegacyID {
		t.Fatal("equal content lost distinct source IDs")
	}
	if got := plan[1].Request.Memories[0].Tags; len(got) != 2 || got[0] != "z" || got[1] != "a" {
		t.Fatalf("source tag order changed: %v", got)
	}
}

func TestPlanLegacyMemoryRejectsStaleSnapshotScopeAndLifecycle(t *testing.T) {
	id := "a36b4afa-be55-4436-8449-a9bb94df2372"
	global := GlobalScopeIdent
	parsed, err := ParseLegacySnapshot([]byte(pinnedLegacySnapshot), pinnedLegacyHash)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		field string
		value any
	}{
		{"project", "project", nil}, {"superseded", "superseded_by", "newer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := planFixture(id, global)
			row.Fields["tags"] = nil
			row.Fields[tc.field] = tc.value
			row.Snapshot = parsed
			row.CurrentRevision = 1
			source := &LegacyMemorySource{SHA256: strings.Repeat("a", 64), Memories: map[string]LegacyMemory{id: row}}
			options := LegacyImportOptions{SourceNamespace: "fixture", Projects: []LegacyProjectMapping{{Source: &global, Destination: global}, {Destination: "alpha"}}}
			if _, err := PlanLegacyMemory(source, options); err == nil {
				t.Fatal("accepted stale source snapshot")
			}
		})
	}
}

func TestPlanLegacyMemoryRejectsManyToOneMappings(t *testing.T) {
	a, b := "a36b4afa-be55-4436-8449-a9bb94df2372", "b36b4afa-be55-4436-8449-a9bb94df2372"
	source := &LegacyMemorySource{SHA256: strings.Repeat("a", 64), Memories: map[string]LegacyMemory{a: planFixture(a, nil), b: planFixture(b, nil)}}
	options := LegacyImportOptions{SourceNamespace: "fixture", Projects: []LegacyProjectMapping{{Destination: "alpha"}}, Records: map[string]LegacyGatewayMapping{a: {GatewayID: b, BaseRevision: 1}}}
	if _, err := PlanLegacyMemory(source, options); err == nil {
		t.Fatal("explicit mapping collided with another source's preserved ID")
	}
	options.Records[b] = LegacyGatewayMapping{GatewayID: b, BaseRevision: 1}
	if _, err := PlanLegacyMemory(source, options); err == nil {
		t.Fatal("two explicit mappings targeted same record")
	}
}

func TestPlanLegacyMemoryRejectsAmbiguityAndUnsupportedRows(t *testing.T) {
	id := "a36b4afa-be55-4436-8449-a9bb94df2372"
	for _, tc := range []struct {
		name   string
		mutate func(*LegacyMemorySource, *LegacyImportOptions)
	}{
		{"missing mapping", func(_ *LegacyMemorySource, o *LegacyImportOptions) { o.Projects = nil }},
		{"duplicate mapping", func(_ *LegacyMemorySource, o *LegacyImportOptions) { o.Projects = append(o.Projects, o.Projects[0]) }},
		{"invalid tags", func(s *LegacyMemorySource, _ *LegacyImportOptions) { s.Memories[id].Fields["tags"] = "not json" }},
		{"invalid timestamp", func(s *LegacyMemorySource, _ *LegacyImportOptions) { s.Memories[id].Fields["created_at"] = "yesterday" }},
		{"unknown ID mapping", func(_ *LegacyMemorySource, o *LegacyImportOptions) {
			o.Records = map[string]LegacyGatewayMapping{"missing": {GatewayID: id, BaseRevision: 1}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := &LegacyMemorySource{SHA256: strings.Repeat("a", 64), Memories: map[string]LegacyMemory{id: planFixture(id, nil)}}
			options := LegacyImportOptions{SourceNamespace: "fixture", Projects: []LegacyProjectMapping{{Destination: "alpha"}}}
			tc.mutate(source, &options)
			if _, err := PlanLegacyMemory(source, options); err == nil {
				t.Fatal("accepted ambiguous or invalid input")
			}
		})
	}
}
