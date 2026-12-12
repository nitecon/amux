package memory

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/nitecon/amux/storage"
)

func graphImportFixture(id, content string, tags []string, relationships string) ImportCurrentItem {
	item := importFixture(id)
	raw := strings.Replace(item.SnapshotJSON, "\"body\":\"<>&\u2028\"", fmt.Sprintf(`"body":%q`, content), 1)
	raw = strings.Replace(raw, `"relationships":[]`, `"relationships":`+relationships, 1)
	encodedTags, _ := json.Marshal(tags)
	raw = strings.Replace(raw, `"tags":null`, `"tags":`+string(encodedTags), 1)
	sum := sha256.Sum256([]byte(raw))
	item.Content = content
	item.Tags = tags
	item.SnapshotJSON = raw
	item.SemanticHash = fmt.Sprintf("%x", sum)
	return item
}

func TestNativeSearchExpandsAuthorizedCurrentGraphAfterRerank(t *testing.T) {
	store := searchFixtureStore(t)
	const seedID = "00000000-0000-4000-8000-000000000001"
	const targetID = "ffffffff-ffff-4fff-8fff-ffffffffffff"
	seed := graphImportFixture(seedID, "dog seed", []string{"keep"}, fmt.Sprintf(`[{"dst_memory_id":%q,"dst_ref":%q,"relation":"supports","confidence":"asserted","producer":"fixture","ordinal":0,"metadata":{}}]`, targetID, targetID))
	target := graphImportFixture(targetID, "dog neighbor", []string{"keep"}, "[]")
	req := ImportCurrentRequest{SourceNamespace: "graph-fixture", SourceSHA256: strings.Repeat("b", 64), Memories: []ImportCurrentItem{seed, target}}
	if got, err := ImportCurrent(t.Context(), store, "alpha", req); err != nil || len(got.Results) != 2 || got.Results[0].Action != "created" || got.Results[1].Action != "created" {
		t.Fatalf("import graph records: %+v %v", got, err)
	}
	for i := 0; i < 10; i++ {
		id := fmt.Sprintf("10000000-0000-4000-8000-%012d", i)
		insertSearchFixture(t, store, id, "alpha", "dog distractor", int64(100+i))
	}
	model := &searchFixtureModel{}
	if _, err := rebuildSearchWithModel(t.Context(), store, "alpha", model); err != nil {
		t.Fatal(err)
	}
	depth := 1
	request := RetrievalRequest{Query: "dog", Limit: 3, Rerank: boolPointer(false), Tag: "keep", GraphDepth: &depth}
	result, err := hybridSearchWithModel(t.Context(), store, "alpha", request, model)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Results) != 2 || result.Results[0].Memory.ID != seedID || result.Results[1].Memory.ID != targetID {
		t.Fatalf("graph expansion result=%+v", result.Results)
	}
	if result.Results[1].GraphRelation == nil || *result.Results[1].GraphRelation != "supports" || result.Results[1].GraphDistance == nil || *result.Results[1].GraphDistance != 1 {
		t.Fatalf("missing graph provenance: %+v", result.Results[1])
	}
	withoutGraph := request
	zero := 0
	withoutGraph.GraphDepth = &zero
	flat, err := hybridSearchWithModel(t.Context(), store, "alpha", withoutGraph, model)
	if err != nil || len(flat.Results) != 1 || flat.Results[0].Memory.ID != seedID {
		t.Fatalf("depth zero should disable expansion: %+v %v", flat, err)
	}
}

func TestNativeSearchExpandsGraphWhenCorpusHoldsUnreadableLegacyOKF(t *testing.T) {
	store := searchFixtureStore(t)
	const seedID = "00000000-0000-4000-8000-000000000021"
	const targetID = "ffffffff-ffff-4fff-8fff-fffffffffff2"
	seed := graphImportFixture(seedID, "dog seed", []string{"keep"}, fmt.Sprintf(`[{"dst_memory_id":%q,"dst_ref":%q,"relation":"supports","confidence":"asserted","producer":"fixture","ordinal":0,"metadata":{}}]`, targetID, targetID))
	target := graphImportFixture(targetID, "neighbor only", []string{"keep"}, "[]")
	req := ImportCurrentRequest{SourceNamespace: "graph-legacy-fixture", SourceSHA256: strings.Repeat("d", 64), Memories: []ImportCurrentItem{seed, target}}
	if _, err := ImportCurrent(t.Context(), store, "alpha", req); err != nil {
		t.Fatal(err)
	}
	legacy := storage.GatewayMemory{ID: "legacy-untyped", ProjectIdent: "alpha", Content: "dog legacy", MemoryType: "project", Tags: []string{"keep"}, ContentHash: memoryHash("dog legacy"), ServerRevision: 50, CreatedAt: 1, UpdatedAt: 1, OKF: json.RawMessage(`{"document":"---\ntitle: untyped\n---\nlegacy"}`)}
	if err := store.WithGatewayMemoryTx(t.Context(), func(tx *storage.GatewayMemoryTx) error { return tx.InsertMemory(t.Context(), legacy) }); err != nil {
		t.Fatal(err)
	}
	if _, err := currentRecordOKFDocument(legacy); err == nil {
		t.Fatal("fixture legacy OKF must be unreadable")
	}
	for i := 0; i < 10; i++ {
		insertSearchFixture(t, store, fmt.Sprintf("10000000-0000-4000-8000-%012d", i), "alpha", "dog distractor", int64(100+i))
	}
	model := &searchFixtureModel{}
	if _, err := rebuildSearchWithModel(t.Context(), store, "alpha", model); err != nil {
		t.Fatal(err)
	}
	depth := 1
	request := RetrievalRequest{Query: "dog", Limit: 3, Rerank: boolPointer(false), Tag: "keep", GraphDepth: &depth}
	result, err := hybridSearchWithModel(t.Context(), store, "alpha", request, model)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range result.Results {
		if item.Memory.ID == targetID && item.GraphRelation != nil && *item.GraphRelation == "supports" {
			return
		}
	}
	t.Fatalf("legacy unreadable record disabled graph expansion: %d results", len(result.Results))
}

func TestNativeSearchOnlyProjectAndNoProjectBoost(t *testing.T) {
	store := searchFixtureStore(t)
	insertSearchFixture(t, store, "project", "alpha", "dog same", 1)
	insertSearchFixture(t, store, "global", GlobalScopeIdent, "dog same", 1)
	insertSearchFixture(t, store, "prior", "private", "dog same", 1)
	model := &searchFixtureModel{}
	for _, project := range []string{"alpha", GlobalScopeIdent, "private"} {
		if _, err := rebuildSearchWithModel(t.Context(), store, project, model); err != nil {
			t.Fatal(err)
		}
	}
	request := searchFixtureRequest("dog")
	request.Limit = 3
	request.OnlyProject = "private"
	filtered, err := hybridSearchWithModel(t.Context(), store, "alpha", request, model)
	if err != nil || len(filtered.Results) != 1 || filtered.Results[0].Memory.ProjectIdent != "private" {
		t.Fatalf("only-project result=%+v %v", filtered, err)
	}
	request.OnlyProject = "__global__"
	filtered, err = hybridSearchWithModel(t.Context(), store, GlobalScopeIdent, request, model)
	if err != nil || len(filtered.Results) != 1 || filtered.Results[0].Memory.ID != "global" {
		t.Fatalf("global scope widened by only-project: %+v %v", filtered, err)
	}
	request.OnlyProject = "private"
	filtered, err = hybridSearchWithModel(t.Context(), store, GlobalScopeIdent, request, model)
	if err != nil || len(filtered.Results) != 0 {
		t.Fatalf("only-project widened explicit global scope: %+v %v", filtered, err)
	}

	request.OnlyProject = ""
	request.NoProjectBoost = true
	flat, err := hybridSearchWithModel(t.Context(), store, "alpha", request, model)
	if err != nil || len(flat.Results) != 3 {
		t.Fatalf("no-boost result=%+v %v", flat, err)
	}
	if flat.Results[0].Memory.ID != "global" {
		t.Fatalf("disabled boosts changed base tie ordering: %+v", flat.Results)
	}
	boostedRequest := request
	boostedRequest.NoProjectBoost = false
	boosted, err := hybridSearchWithModel(t.Context(), store, "alpha", boostedRequest, model)
	if err != nil || len(boosted.Results) != 3 || boosted.Results[0].Memory.ID != "project" {
		t.Fatalf("default project boost not applied: %+v %v", boosted, err)
	}
}

func TestNativeSearchGraphDepthTwoUsesFilteredTransit(t *testing.T) {
	store := searchFixtureStore(t)
	const seedID = "00000000-0000-4000-8000-000000000011"
	const transitID = "20000000-0000-4000-8000-000000000011"
	const targetID = "ffffffff-ffff-4fff-8fff-fffffffffff1"
	seed := graphImportFixture(seedID, "dog seed", []string{"keep"}, fmt.Sprintf(`[{"dst_memory_id":%q,"dst_ref":%q,"relation":"links_to","confidence":"asserted","producer":"fixture","ordinal":0,"metadata":{}}]`, transitID, transitID))
	transit := graphImportFixture(transitID, "transit only", []string{"hidden"}, fmt.Sprintf(`[{"dst_memory_id":%q,"dst_ref":%q,"relation":"supports","confidence":"asserted","producer":"fixture","ordinal":0,"metadata":{}}]`, targetID, targetID))
	target := graphImportFixture(targetID, "neighbor only", []string{"keep"}, "[]")
	request := ImportCurrentRequest{SourceNamespace: "graph-depth-fixture", SourceSHA256: strings.Repeat("c", 64), Memories: []ImportCurrentItem{seed, transit, target}}
	if got, err := ImportCurrent(t.Context(), store, "alpha", request); err != nil || len(got.Results) != 3 {
		t.Fatalf("import graph chain: %+v %v", got, err)
	}
	for i := 0; i < 10; i++ {
		id := fmt.Sprintf("40000000-0000-4000-8000-%012d", i)
		insertSearchFixture(t, store, id, "alpha", "dog distractor", int64(100+i))
	}
	model := &searchFixtureModel{}
	if _, err := rebuildSearchWithModel(t.Context(), store, "alpha", model); err != nil {
		t.Fatal(err)
	}
	depth := 2
	search := RetrievalRequest{Query: "dog", Limit: 3, Rerank: boolPointer(false), Tag: "keep", GraphDepth: &depth}
	result, err := hybridSearchWithModel(t.Context(), store, "alpha", search, model)
	if err != nil || len(result.Results) != 2 || result.Results[0].Memory.ID != seedID || result.Results[1].Memory.ID != targetID {
		t.Fatalf("depth-two result=%+v %v", result, err)
	}
	if result.Results[1].GraphRelation == nil || *result.Results[1].GraphRelation != "supports" || result.Results[1].GraphDistance == nil || *result.Results[1].GraphDistance != 2 {
		t.Fatalf("depth-two provenance=%+v", result.Results[1])
	}
}

func TestNativeGlobalSearchDoesNotResolveEdgesIntoOtherProjects(t *testing.T) {
	store := searchFixtureStore(t)
	const sourceID = "00000000-0000-4000-8000-000000000021"
	const privateID = "10000000-0000-4000-8000-000000000021"
	private := graphImportFixture(privateID, "dog private", []string{"keep"}, "[]")
	source := graphImportFixture(sourceID, "dog global", []string{"keep"}, fmt.Sprintf(`[{"dst_memory_id":%q,"dst_ref":%q,"relation":"supports","confidence":"asserted","producer":"fixture","ordinal":0,"metadata":{}}]`, privateID, privateID))
	request := ImportCurrentRequest{SourceNamespace: "global-edge-fixture", SourceSHA256: strings.Repeat("d", 64), Memories: []ImportCurrentItem{source}}
	if got, err := ImportCurrent(t.Context(), store, GlobalScopeIdent, request); err != nil || len(got.Results) != 1 {
		t.Fatalf("import global source: %+v %v", got, err)
	}
	request = ImportCurrentRequest{SourceNamespace: "private-edge-fixture", SourceSHA256: strings.Repeat("e", 64), Memories: []ImportCurrentItem{private}}
	if got, err := ImportCurrent(t.Context(), store, "private", request); err != nil || len(got.Results) != 1 {
		t.Fatalf("import private target: %+v %v", got, err)
	}
	model := &searchFixtureModel{}
	for _, project := range []string{GlobalScopeIdent, "private"} {
		if _, err := rebuildSearchWithModel(t.Context(), store, project, model); err != nil {
			t.Fatal(err)
		}
	}
	depth := 2
	result, err := hybridSearchWithModel(t.Context(), store, GlobalScopeIdent, RetrievalRequest{Query: "dog", Limit: 3, Rerank: boolPointer(false), GraphDepth: &depth}, model)
	if err != nil || len(result.Results) != 1 || result.Results[0].Memory.ID != sourceID || result.Results[0].GraphRelation != nil {
		t.Fatalf("global graph leaked another scope: %+v %v", result, err)
	}
}

func TestNativeSearchFallsBackToTextWhenCurrentAliasesAreAmbiguous(t *testing.T) {
	store := searchFixtureStore(t)
	const sourceID = "00000000-0000-4000-8000-000000000031"
	item := graphImportFixture(sourceID, "dog shared source identity", []string{"keep"}, "[]")
	for i, project := range []string{"alpha", "private"} {
		gatewayID := fmt.Sprintf("%08d-0000-4000-8000-000000000031", i+1)
		record := storage.GatewayMemory{ID: gatewayID, ProjectIdent: project, Content: item.Content, MemoryType: item.MemoryType, Tags: item.Tags, ContentHash: memoryHash(item.Content), ServerRevision: 1, CreatedAt: 1, UpdatedAt: 1}
		if err := store.WithGatewayMemoryTx(t.Context(), func(tx *storage.GatewayMemoryTx) error { return tx.InsertMemory(t.Context(), record) }); err != nil {
			t.Fatal(err)
		}
		revision := int64(1)
		mapped := item
		mapped.GatewayID = &gatewayID
		mapped.BaseRevision = &revision
		request := ImportCurrentRequest{SourceNamespace: "same-source-id-" + project, SourceSHA256: strings.Repeat("f", 64), Memories: []ImportCurrentItem{mapped}}
		if got, err := ImportCurrent(t.Context(), store, project, request); err != nil || len(got.Results) != 1 || got.Results[0].Action != "mapped" {
			t.Fatalf("import duplicate source alias into %s: %+v %v", project, got, err)
		}
	}
	model := &searchFixtureModel{}
	for _, project := range []string{"alpha", "private"} {
		if _, err := rebuildSearchWithModel(t.Context(), store, project, model); err != nil {
			t.Fatal(err)
		}
	}
	depth := 1
	result, err := hybridSearchWithModel(t.Context(), store, "alpha", RetrievalRequest{Query: "dog", Limit: 3, Rerank: boolPointer(false), GraphDepth: &depth}, model)
	if err != nil || len(result.Results) != 2 {
		t.Fatalf("advisory alias collision discarded textual results: %+v %v", result, err)
	}
	for _, item := range result.Results {
		if item.GraphRelation != nil || item.GraphDistance != nil {
			t.Fatalf("ambiguous alias unexpectedly resolved: %+v", item)
		}
	}
}

func boolPointer(v bool) *bool { return &v }
