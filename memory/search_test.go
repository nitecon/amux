package memory

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nitecon/amux/storage"
)

type searchFixtureModel struct {
	embedHook               func(string)
	rerankHook              func([]string)
	embedError, rerankError error
	embedCalls              int
}

func (m *searchFixtureModel) Embed(ctx context.Context, text string) ([]float32, error) {
	m.embedCalls++
	if m.embedHook != nil {
		m.embedHook(text)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if m.embedError != nil {
		return nil, m.embedError
	}
	vector := make([]float32, searchDimension)
	if text == "canine" || strings.Contains(text, "dog") {
		vector[0] = 1
	} else {
		vector[1] = 1
	}
	return vector, nil
}

func (m *searchFixtureModel) Rerank(ctx context.Context, query string, texts []string) ([]float32, error) {
	if m.rerankHook != nil {
		m.rerankHook(texts)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if m.rerankError != nil {
		return nil, m.rerankError
	}
	scores := make([]float32, len(texts))
	for i := range scores {
		scores[i] = float32(i+1) / float32(len(texts)+1)
	}
	return scores, nil
}

var searchFixtureDB struct {
	once sync.Once
	data []byte
	err  error
}

func searchFixtureStore(t *testing.T) *storage.Store {
	t.Helper()
	searchFixtureDB.once.Do(func() {
		path := filepath.Join(t.TempDir(), "search-template.sqlite")
		store, err := storage.Open(t.Context(), path)
		if err != nil {
			searchFixtureDB.err = err
			return
		}
		if err := store.Close(); err != nil {
			searchFixtureDB.err = err
			return
		}
		searchFixtureDB.data, searchFixtureDB.err = os.ReadFile(path)
	})
	if searchFixtureDB.err != nil {
		t.Fatalf("initialize SQLite search fixture: %v", searchFixtureDB.err)
	}
	// Clone the closed database so every test has isolated SQLite state.
	path := filepath.Join(t.TempDir(), "search.sqlite")
	if err := os.WriteFile(path, searchFixtureDB.data, 0600); err != nil {
		t.Fatal(err)
	}
	store, err := storage.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	for _, project := range []string{"alpha", "private", GlobalScopeIdent} {
		if err := store.InsertProject(t.Context(), storage.Project{Ident: project, ChannelName: project, Kind: "adhoc"}); err != nil {
			t.Fatal(err)
		}
	}
	return store
}

func insertSearchFixture(t *testing.T, store *storage.Store, id, project, content string, revision int64) storage.GatewayMemory {
	t.Helper()
	record := storage.GatewayMemory{ID: id, ProjectIdent: project, Content: content, MemoryType: "project", Tags: []string{"original"}, ContentHash: memoryHash(content), ServerRevision: revision, CreatedAt: 1, UpdatedAt: 1}
	if err := store.WithGatewayMemoryTx(t.Context(), func(tx *storage.GatewayMemoryTx) error { return tx.InsertMemory(t.Context(), record) }); err != nil {
		t.Fatal(err)
	}
	return record
}

func searchFixtureRequest(query string) RetrievalRequest {
	off := false
	return RetrievalRequest{Query: query, Limit: 2, Rerank: &off}
}

func TestNativeHybridSearchUsesBothChannels(t *testing.T) {
	store := searchFixtureStore(t)
	insertSearchFixture(t, store, "a-lexical", "alpha", "canine reference", 1)
	insertSearchFixture(t, store, "b-semantic", "alpha", "dog companion", 2)
	model := &searchFixtureModel{}
	if _, err := hybridSearchWithModel(t.Context(), store, "alpha", searchFixtureRequest("canine"), model); !errors.Is(err, ErrSearchIndexIncomplete) {
		t.Fatalf("unindexed search=%v", err)
	}
	rebuilt, err := rebuildSearchWithModel(t.Context(), store, "alpha", model)
	if err != nil || rebuilt.Indexed != 2 {
		t.Fatalf("rebuild=%+v %v", rebuilt, err)
	}
	response, err := hybridSearchWithModel(t.Context(), store, "alpha", searchFixtureRequest("canine"), model)
	if err != nil {
		t.Fatal(err)
	}
	if len(response.Results) != 2 || response.Results[0].Memory.ID != "a-lexical" || response.Results[1].Memory.ID != "b-semantic" {
		t.Fatalf("hybrid results=%+v", response)
	}
	if response.Results[0].BM25Rank == nil || *response.Results[0].BM25Rank != 0 || response.Results[1].BM25Rank != nil || response.Results[1].VectorRank == nil || *response.Results[1].VectorRank != 0 {
		t.Fatalf("channel evidence=%+v", response.Results)
	}
	before := model.embedCalls
	second, err := rebuildSearchWithModel(t.Context(), store, "alpha", model)
	if err != nil || second.Skipped != 2 || model.embedCalls != before {
		t.Fatalf("idempotent rebuild=%+v %v calls=%d", second, err, model.embedCalls-before)
	}
	for _, query := range []string{"AND", "has\x00nul", strings.Repeat("x", 4097)} {
		before := model.embedCalls
		got, err := hybridSearchWithModel(t.Context(), store, "alpha", searchFixtureRequest(query), model)
		if err != nil || len(got.Results) != 2 || model.embedCalls != before+1 {
			t.Fatalf("semantic channel for invalid lexical query=%+v %v", got, err)
		}
		for _, match := range got.Results {
			if match.BM25Rank != nil {
				t.Fatalf("invalid lexical query returned lexical hit: %+v", match)
			}
		}
	}
	model.embedError = errors.New("model execution failed")
	if _, err := hybridSearchWithModel(t.Context(), store, "alpha", searchFixtureRequest("canine"), model); !errors.Is(err, ErrSearchUnavailable) {
		t.Fatalf("semantic failure silently fell back: %v", err)
	}
}

func TestNativeSearchRefreshesNewAndChangedRecordsOnDemand(t *testing.T) {
	store := searchFixtureStore(t)
	alpha := insertSearchFixture(t, store, "alpha", "alpha", "dog initial", 1)
	insertSearchFixture(t, store, "global", GlobalScopeIdent, "dog global", 1)
	insertSearchFixture(t, store, "prior", "private", "dog prior art", 1)
	model := &searchFixtureModel{}
	request := searchFixtureRequest("dog")
	request.Limit = 3
	response, err := retrieveWithModel(t.Context(), store, "alpha", request, model)
	if err != nil || len(response.Results) != 3 {
		t.Fatalf("first search=%+v %v", response, err)
	}
	before := model.embedCalls
	if _, err := retrieveWithModel(t.Context(), store, "alpha", request, model); err != nil || model.embedCalls != before+1 {
		t.Fatalf("ready search rebuilt unchanged records: %v embeds=%d", err, model.embedCalls-before)
	}
	content, tags := "dog updated", []string{"new-tag"}
	updated, err := Push(t.Context(), store, "alpha", PushSource{}, []PushItem{{GatewayMemoryID: &alpha.ID, BaseRevision: &alpha.ServerRevision, Content: &content, Tags: &tags}})
	if err != nil || updated.Results[0].Action != "updated" {
		t.Fatalf("update=%+v %v", updated, err)
	}
	before = model.embedCalls
	response, err = retrieveWithModel(t.Context(), store, "alpha", request, model)
	if err != nil || model.embedCalls != before+3 {
		t.Fatalf("refresh=%+v %v embeds=%d", response, err, model.embedCalls-before)
	}
	found := false
	for _, result := range response.Results {
		if result.Memory.ID == alpha.ID {
			found = result.Memory.Content == content && reflect.DeepEqual(result.Memory.Tags, tags) && result.Memory.ServerRevision == *updated.Results[0].ServerRevision
		}
	}
	if !found {
		t.Fatalf("refreshed result did not use current record: %+v", response)
	}
}

func TestNativeSearchRefreshDoesNotLoopThroughConcurrentWrites(t *testing.T) {
	store := searchFixtureStore(t)
	alpha := insertSearchFixture(t, store, "alpha", "alpha", "dog initial", 1)
	model := &searchFixtureModel{}
	changed := false
	model.embedHook = func(text string) {
		if changed || !strings.Contains(text, "dog initial") {
			return
		}
		changed = true
		content := "dog concurrent change"
		result, err := Push(t.Context(), store, "alpha", PushSource{}, []PushItem{{GatewayMemoryID: &alpha.ID, BaseRevision: &alpha.ServerRevision, Content: &content}})
		if err != nil || result.Results[0].Action != "updated" {
			t.Fatalf("concurrent update=%+v %v", result, err)
		}
	}
	if result, err := retrieveWithModel(t.Context(), store, "alpha", searchFixtureRequest("dog"), model); !errors.Is(err, ErrSearchIndexIncomplete) || result != nil || !changed {
		t.Fatalf("racing refresh=%+v %v changed=%v", result, err, changed)
	}
	if model.embedCalls != 2 {
		t.Fatalf("refresh looped after a guarded publication conflict: embeds=%d", model.embedCalls)
	}
	model.embedHook = nil
	result, err := retrieveWithModel(t.Context(), store, "alpha", searchFixtureRequest("dog"), model)
	if err != nil || len(result.Results) != 1 || result.Results[0].Memory.Content != "dog concurrent change" {
		t.Fatalf("retry after concurrent write=%+v %v", result, err)
	}
}

func TestNativeHybridSearchRanksProjectGlobalAndPriorArt(t *testing.T) {
	store := searchFixtureStore(t)
	// Reverse ID order makes the unboosted ranks favor prior art, so this
	// exercises scope ranking rather than relying on SQL/ID order.
	insertSearchFixture(t, store, "z-project", "alpha", "dog conventions", 1)
	insertSearchFixture(t, store, "m-global", GlobalScopeIdent, "dog conventions", 1)
	insertSearchFixture(t, store, "a-prior", "private", "dog conventions", 1)
	model := &searchFixtureModel{}
	for _, scope := range []string{"alpha", GlobalScopeIdent, "private"} {
		if _, err := rebuildSearchWithModel(t.Context(), store, scope, model); err != nil {
			t.Fatal(err)
		}
	}
	request := searchFixtureRequest("dog")
	request.Limit = 3
	response, err := hybridSearchWithModel(t.Context(), store, "alpha", request, model)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"z-project", "m-global", "a-prior"}
	if len(response.Results) != len(want) {
		t.Fatalf("ranked corpus=%+v", response)
	}
	for i, id := range want {
		if response.Results[i].Memory.ID != id {
			t.Fatalf("rank %d=%+v, want %s; response=%+v", i, response.Results[i], id, response)
		}
	}
	global, err := hybridSearchWithModel(t.Context(), store, GlobalScopeIdent, request, model)
	if err != nil || len(global.Results) != 1 || global.Results[0].Memory.ID != "m-global" {
		t.Fatalf("explicit global scope=%+v %v", global, err)
	}
	// A new unindexed prior-art record must not be silently omitted from a
	// purported full-corpus search. Rebuilding that scope restores readiness.
	insertSearchFixture(t, store, "b-new-prior", "private", "dog decisions", 2)
	if _, err := hybridSearchWithModel(t.Context(), store, "alpha", request, model); !errors.Is(err, ErrSearchIndexIncomplete) {
		t.Fatalf("incomplete prior-art index=%v", err)
	}
	if _, err := rebuildSearchWithModel(t.Context(), store, "private", model); err != nil {
		t.Fatal(err)
	}
	if _, err := hybridSearchWithModel(t.Context(), store, "alpha", request, model); err != nil {
		t.Fatal(err)
	}
}

func TestNativeSearchIncludesProjectFirstPopulatedDuringEmbedding(t *testing.T) {
	store := searchFixtureStore(t)
	insertSearchFixture(t, store, "project-record", "alpha", "dog project", 1)
	model := &searchFixtureModel{}
	if _, err := rebuildSearchWithModel(t.Context(), store, "alpha", model); err != nil {
		t.Fatal(err)
	}
	model.embedHook = func(string) {
		insertSearchFixture(t, store, "new-prior", "private", "dog prior", 1)
		model.embedHook = nil
	}
	if _, err := hybridSearchWithModel(t.Context(), store, "alpha", searchFixtureRequest("dog"), model); !errors.Is(err, ErrSearchIndexIncomplete) {
		t.Fatalf("new project record omitted from corpus snapshot: %v", err)
	}
}

func TestNativeSearchInvalidatesMetadataAndTombstoneAtomically(t *testing.T) {
	store := searchFixtureStore(t)
	record := insertSearchFixture(t, store, "alpha-record", "alpha", "dog companion", 1)
	model := &searchFixtureModel{}
	if _, err := rebuildSearchWithModel(t.Context(), store, "alpha", model); err != nil {
		t.Fatal(err)
	}
	tags := []string{"changed"}
	changed, err := Push(t.Context(), store, "alpha", PushSource{}, []PushItem{{GatewayMemoryID: &record.ID, BaseRevision: &record.ServerRevision, Content: &record.Content, Tags: &tags}})
	if err != nil || changed.Results[0].Action != "updated" {
		t.Fatalf("metadata update=%+v %v", changed, err)
	}
	if _, err := hybridSearchWithModel(t.Context(), store, "alpha", searchFixtureRequest("canine"), model); !errors.Is(err, ErrSearchIndexIncomplete) {
		t.Fatalf("metadata-only update retained index: %v", err)
	}
	if _, err := rebuildSearchWithModel(t.Context(), store, "alpha", model); err != nil {
		t.Fatal(err)
	}
	response, err := hybridSearchWithModel(t.Context(), store, "alpha", searchFixtureRequest("canine"), model)
	if err != nil || len(response.Results) != 1 || !reflect.DeepEqual(response.Results[0].Memory.Tags, tags) {
		t.Fatalf("metadata search=%+v %v", response, err)
	}
	// A missing ID under a different project must not invalidate its real owner.
	if _, err := Push(t.Context(), store, "private", PushSource{}, []PushItem{{GatewayMemoryID: &record.ID, Deleted: true}}); err != nil {
		t.Fatal(err)
	}
	if _, err := hybridSearchWithModel(t.Context(), store, "alpha", searchFixtureRequest("canine"), model); err != nil {
		t.Fatalf("foreign tombstone invalidated index: %v", err)
	}
	revision := *changed.Results[0].ServerRevision
	if _, err := Push(t.Context(), store, "alpha", PushSource{}, []PushItem{{GatewayMemoryID: &record.ID, BaseRevision: &revision, Deleted: true}}); err != nil {
		t.Fatal(err)
	}
	response, err = hybridSearchWithModel(t.Context(), store, "alpha", searchFixtureRequest("canine"), model)
	if err != nil || len(response.Results) != 0 {
		t.Fatalf("tombstone remained searchable=%+v %v", response, err)
	}
}

func TestNativeSearchDiscardsBuildRacingMetadataAndReturnsScoredSnapshot(t *testing.T) {
	store := searchFixtureStore(t)
	record := insertSearchFixture(t, store, "record", "alpha", "dog companion", 1)
	model := &searchFixtureModel{}
	update := func(content string) {
		t.Helper()
		err := store.WithGatewayMemoryTx(t.Context(), func(tx *storage.GatewayMemoryTx) error {
			record.ServerRevision++
			record.Content = content
			record.ContentHash = memoryHash(content)
			return tx.UpdateMemory(t.Context(), record)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	model.embedHook = func(string) { model.embedHook = nil; update(record.Content) }
	built, err := rebuildSearchWithModel(t.Context(), store, "alpha", model)
	if err != nil || built.Conflicts != 1 || built.Indexed != 0 {
		t.Fatalf("racing build=%+v %v", built, err)
	}
	if _, err := hybridSearchWithModel(t.Context(), store, "alpha", searchFixtureRequest("canine"), model); !errors.Is(err, ErrSearchIndexIncomplete) {
		t.Fatalf("stale build visible: %v", err)
	}
	if _, err := rebuildSearchWithModel(t.Context(), store, "alpha", model); err != nil {
		t.Fatal(err)
	}
	wantRevision := record.ServerRevision
	model.rerankHook = func([]string) { update("new canonical body") }
	on := true
	request := searchFixtureRequest("canine")
	request.Rerank = &on
	response, err := hybridSearchWithModel(t.Context(), store, "alpha", request, model)
	if err != nil || len(response.Results) != 1 || response.Results[0].Memory.ServerRevision != wantRevision || response.Results[0].Memory.Content != "dog companion" {
		t.Fatalf("scores attached to newer revision=%+v %v", response, err)
	}
	if _, err := hybridSearchWithModel(t.Context(), store, "alpha", request, model); !errors.Is(err, ErrSearchIndexIncomplete) {
		t.Fatalf("new revision reused old vector: %v", err)
	}
}

func TestNativeSearchRerankMetadataFallbackAndLifecycle(t *testing.T) {
	store := searchFixtureStore(t)
	record := insertSearchFixture(t, store, "a", "alpha", "dog current canonical body", 1)
	insertSearchFixture(t, store, "b", "alpha", "canine reference", 2)
	document := "---\ntype: Agent Memory/project\ntitle: A title\ndescription: A description\nstatus: stable\ntags: [old]\n---\nolder envelope body"
	record.OKF, _ = json.Marshal(map[string]any{"document": document})
	if err := store.WithGatewayMemoryTx(t.Context(), func(tx *storage.GatewayMemoryTx) error { return tx.UpdateMemory(t.Context(), record) }); err != nil {
		t.Fatal(err)
	}
	model := &searchFixtureModel{}
	if _, err := rebuildSearchWithModel(t.Context(), store, "alpha", model); err != nil {
		t.Fatal(err)
	}
	baseline, err := hybridSearchWithModel(t.Context(), store, "alpha", searchFixtureRequest("canine"), model)
	if err != nil {
		t.Fatal(err)
	}
	on := true
	request := searchFixtureRequest("canine")
	request.Rerank = &on
	model.rerankHook = func(texts []string) {
		found := false
		for _, text := range texts {
			if text == "A title\nA description\nAgent Memory/project\noriginal\ndog current canonical body" {
				found = true
			}
		}
		if !found {
			t.Fatalf("rerank did not use canonical content/tags with OKF metadata: %q", texts)
		}
	}
	model.rerankError = errors.New("reranker unavailable")
	fallback, err := hybridSearchWithModel(t.Context(), store, "alpha", request, model)
	if err != nil || !reflect.DeepEqual(fallback, baseline) {
		t.Fatalf("rerank fallback changed RRF: %+v %v", fallback, err)
	}
	model.rerankError = nil
	reranked, err := hybridSearchWithModel(t.Context(), store, "alpha", request, model)
	if err != nil || len(reranked.Results) != 2 || reranked.Results[0].Memory.ID == baseline.Results[0].Memory.ID {
		t.Fatalf("rerank ordering=%+v %v", reranked, err)
	}
	model.rerankHook = nil
	record.ServerRevision = 3
	document = strings.Replace(document, "status: stable", "status: deprecated", 1)
	record.OKF, _ = json.Marshal(map[string]any{"document": document})
	if err := store.WithGatewayMemoryTx(t.Context(), func(tx *storage.GatewayMemoryTx) error { return tx.UpdateMemory(t.Context(), record) }); err != nil {
		t.Fatal(err)
	}
	if _, err := rebuildSearchWithModel(t.Context(), store, "alpha", model); err != nil {
		t.Fatal(err)
	}
	filtered, err := hybridSearchWithModel(t.Context(), store, "alpha", searchFixtureRequest("canine"), model)
	if err != nil || len(filtered.Results) != 1 || filtered.Results[0].Memory.ID != "b" {
		t.Fatalf("deprecated record visible=%+v %v", filtered, err)
	}
}

func TestNativeSearchVectorRejectsIncompatibleAndNonfiniteData(t *testing.T) {
	record := storage.GatewayMemory{ID: "r", ServerRevision: 7}
	vector := make([]float32, searchDimension)
	vector[0] = 1
	encoded, err := encodeSearchVector(vector)
	if err != nil {
		t.Fatal(err)
	}
	doc := storage.GatewayMemorySearchDocument{MemoryID: record.ID, ServerRevision: 7, ProjectionVersion: searchProjectionVersion, ModelIdentity: searchModelIdentity(), Dimension: searchDimension, Vector: encoded}
	decoded, ok := decodeSearchVector(&doc, record, searchModelIdentity())
	if !ok || !reflect.DeepEqual(decoded, vector) {
		t.Fatal("vector round trip")
	}
	for _, mutate := range []func(*storage.GatewayMemorySearchDocument){
		func(d *storage.GatewayMemorySearchDocument) { d.ServerRevision++ },
		func(d *storage.GatewayMemorySearchDocument) { d.ModelIdentity = "other" },
		func(d *storage.GatewayMemorySearchDocument) { d.ProjectionVersion++ },
		func(d *storage.GatewayMemorySearchDocument) { d.Dimension++ },
		func(d *storage.GatewayMemorySearchDocument) { d.Vector = d.Vector[:len(d.Vector)-1] },
	} {
		changed := doc
		mutate(&changed)
		if _, ok := decodeSearchVector(&changed, record, searchModelIdentity()); ok {
			t.Fatal("accepted incompatible projection")
		}
	}
	vector[0] = float32(math.NaN())
	if _, err := encodeSearchVector(vector); err == nil {
		t.Fatal("accepted nonfinite embedding")
	}
}

func TestSearchProjectionIsReusedOnlyWhileTheRecordIsUnchanged(t *testing.T) {
	record := storage.GatewayMemory{ID: "projection-reuse", ProjectIdent: "alpha", ServerRevision: 1, Content: "body", MemoryType: "user", Tags: []string{"one"}}
	now := time.Now()
	_, state, key, err := cachedSearchRecord(record, now)
	if err != nil || state.ConceptType != "user" || state.Superseded || state.Stale {
		t.Fatalf("first projection %+v %v", state, err)
	}
	// Mark the stored entry so reuse is observable.
	searchProjections.Lock()
	entry := searchProjections.records[record.ID]
	entry.state.Superseded, entry.staleAfter = true, now.Add(time.Hour).Format(time.RFC3339)
	searchProjections.records[record.ID] = entry
	searchProjections.Unlock()
	_, state, again, err := cachedSearchRecord(record, now)
	if err != nil || again != key || !state.Superseded || state.Stale {
		t.Fatalf("unchanged record was projected again: %+v %v", state, err)
	}
	if hidden, err := currentSuperseded(record); err != nil || !hidden {
		t.Fatalf("listing did not reuse the projection: %v %v", hidden, err)
	}
	if _, state, _, _ = cachedSearchRecord(record, now.Add(2*time.Hour)); !state.Stale {
		t.Fatal("staleness must follow the search time, not the cached projection")
	}
	changes := map[string]func(*storage.GatewayMemory){
		"type":       func(r *storage.GatewayMemory) { r.MemoryType = "project" },
		"content":    func(r *storage.GatewayMemory) { r.Content = "other" },
		"tags":       func(r *storage.GatewayMemory) { r.Tags = []string{"on", "e"} },
		"revision":   func(r *storage.GatewayMemory) { r.ServerRevision = 2 },
		"project":    func(r *storage.GatewayMemory) { r.ProjectIdent = "beta" },
		"provenance": func(r *storage.GatewayMemory) { r.Provenance = map[string]any{"note": "changed"} },
	}
	for name, change := range changes {
		changed := record
		change(&changed)
		if hidden, err := currentSuperseded(changed); err != nil || hidden {
			t.Fatalf("%s change reused a stale projection: %v %v", name, hidden, err)
		}
	}
	changed := record
	changed.MemoryType = "project"
	if _, state, other, err := cachedSearchRecord(changed, now); err != nil || other == key || state.Superseded || state.ConceptType != "project" {
		t.Fatalf("changed record reused the projection: %+v %v", state, err)
	}
	pruneSearchProjections(map[string]storage.GatewayMemory{})
	searchProjections.Lock()
	_, kept := searchProjections.records[record.ID]
	searchProjections.Unlock()
	if kept {
		t.Fatal("projection of a removed record was kept")
	}
}

func TestCachedGraphEdgesFollowTheCorpus(t *testing.T) {
	first, err := cachedGraphEdges(t.Context(), [sha256.Size]byte{1}, nil)
	if err != nil || first == nil {
		t.Fatalf("edges %v %v", first, err)
	}
	searchProjections.Lock()
	searchProjections.edges = []GraphEdge{{ID: "marker"}}
	searchProjections.Unlock()
	if same, _ := cachedGraphEdges(t.Context(), [sha256.Size]byte{1}, nil); len(same) != 1 || same[0].ID != "marker" {
		t.Fatalf("unchanged corpus projected its edges again: %+v", same)
	}
	if other, _ := cachedGraphEdges(t.Context(), [sha256.Size]byte{2}, nil); len(other) != 0 {
		t.Fatalf("changed corpus reused edges: %+v", other)
	}
}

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
