package memory

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nitecon/amux/storage"
)

const searchProjectionVersion = 1
const searchDimension = 384
const searchMaxQueryBytes = 64 * 1024

var (
	ErrSearchIndexIncomplete = errors.New("native memory search could not refresh a complete index; retry the search")
	ErrSearchUnavailable     = errors.New("native memory inference is unavailable; install and check models on the gateway")
	ErrSearchRequest         = errors.New("invalid memory search request")
)

// RetrievalRequest ranks the bound project's memories, global guidance and
// other authorized gateway projects as prior art. An explicit global scope
// searches only global guidance.
type RetrievalRequest struct {
	Query          string `json:"query"`
	Limit          int    `json:"limit"`
	Rerank         *bool  `json:"rerank,omitempty"`
	ConceptType    string `json:"concept_type,omitempty"`
	Tag            string `json:"tag,omitempty"`
	OnlyProject    string `json:"only_project,omitempty"`
	NoProjectBoost bool   `json:"no_project_boost,omitempty"`
	GraphDepth     *int   `json:"graph_depth,omitempty"`
}

type RetrievalResult struct {
	Memory        storage.GatewayMemory `json:"memory"`
	Score         float32               `json:"score"`
	BM25Rank      *int                  `json:"bm25_rank,omitempty"`
	VectorRank    *int                  `json:"vector_rank,omitempty"`
	GraphRelation *string               `json:"graph_relation,omitempty"`
	GraphDistance *int                  `json:"graph_distance,omitempty"`
}

type RetrievalResponse struct {
	ProjectIdent  string            `json:"project_ident"`
	ModelIdentity string            `json:"model_identity"`
	Results       []RetrievalResult `json:"results"`
}

type RebuildResult struct {
	ProjectIdent string `json:"project_ident"`
	Indexed      int    `json:"indexed"`
	Skipped      int    `json:"skipped"`
	Conflicts    int    `json:"conflicts"`
}

func ValidateRetrievalRequest(request RetrievalRequest) error {
	if request.Limit < 0 || request.Limit > 100 || len(request.Query) > searchMaxQueryBytes || !utf8.ValidString(request.Query) {
		return fmt.Errorf("%w: limit must be 0–100 and query valid UTF-8 of at most 64 KiB", ErrSearchRequest)
	}
	if request.GraphDepth != nil && *request.GraphDepth < 0 {
		return fmt.Errorf("%w: graph depth must be nonnegative", ErrSearchRequest)
	}
	return nil
}

type retrievalModel interface {
	Embed(context.Context, string) ([]float32, error)
	Rerank(context.Context, string, []string) ([]float32, error)
}

// searchModelIdentity covers the pinned assets and the actual inference
// preprocessing contract. Change the version when tokenization, pooling,
// normalization or document input changes, even if assets stay unchanged.
func searchModelIdentity() string {
	var manifest inferenceAssetManifest
	if err := json.Unmarshal(inferenceManifest, &manifest); err != nil {
		panic("invalid embedded inference manifest")
	}
	identity := "minilm-384/wordpiece-256/nfd-bert-clean-lower-accents-chinese/masked-f32-mean/l2-eps1e-12/document-v1"
	for _, asset := range manifest.Assets {
		if asset.Name == "minilm/model.onnx" || asset.Name == "minilm/tokenizer.json" {
			identity += "\n" + asset.Name + ":" + asset.SHA256
		}
	}
	return fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(identity)))
}

func validSearchVector(vector []float32) bool {
	if len(vector) != searchDimension {
		return false
	}
	var norm float64
	for _, value := range vector {
		if math.IsNaN(float64(value)) || math.IsInf(float64(value), 0) {
			return false
		}
		norm += float64(value) * float64(value)
	}
	return norm > 0
}

func encodeSearchVector(vector []float32) ([]byte, error) {
	if !validSearchVector(vector) {
		return nil, fmt.Errorf("embedding requires %d finite values with a nonzero norm", searchDimension)
	}
	result := make([]byte, len(vector)*4)
	for i, value := range vector {
		binary.LittleEndian.PutUint32(result[i*4:], math.Float32bits(value))
	}
	return result, nil
}

func decodeSearchVector(document *storage.GatewayMemorySearchDocument, record storage.GatewayMemory, identity string) ([]float32, bool) {
	if document == nil || document.MemoryID != record.ID || document.ServerRevision != record.ServerRevision || document.ProjectionVersion != searchProjectionVersion || document.ModelIdentity != identity || document.Dimension != searchDimension || len(document.Vector) != searchDimension*4 {
		return nil, false
	}
	vector := make([]float32, searchDimension)
	for i := range vector {
		vector[i] = math.Float32frombits(binary.LittleEndian.Uint32(document.Vector[i*4:]))
	}
	return vector, validSearchVector(vector)
}

// RebuildSearch explicitly rebuilds derived data for existing canonical records.
// Model execution happens outside writer transactions; publication is guarded
// against metadata changes and tombstones, not merely content hash changes.
func RebuildSearch(ctx context.Context, store *storage.Store, project string) (*RebuildResult, error) {
	project, err := retrievalProject(ctx, store, project)
	if err != nil {
		return nil, err
	}
	engine, err := openSearchInference(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrSearchUnavailable, err)
	}
	defer engine.Close()
	return rebuildCorpusWithModel(ctx, store, project, engine)
}

func rebuildCorpusWithModel(ctx context.Context, store *storage.Store, project string, model retrievalModel) (*RebuildResult, error) {
	var scopes []string
	if err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		var err error
		scopes, err = retrievalScopes(ctx, tx, project)
		return err
	}); err != nil {
		return nil, err
	}
	result := &RebuildResult{ProjectIdent: project}
	for _, scope := range scopes {
		rebuilt, err := rebuildSearchWithModel(ctx, store, scope, model)
		if err != nil {
			return nil, err
		}
		result.Indexed += rebuilt.Indexed
		result.Skipped += rebuilt.Skipped
		result.Conflicts += rebuilt.Conflicts
	}
	return result, nil
}

func rebuildSearchWithModel(ctx context.Context, store *storage.Store, project string, model retrievalModel) (*RebuildResult, error) {
	result := &RebuildResult{ProjectIdent: project}
	identity := searchModelIdentity()
	after := ""
	for {
		var page []storage.GatewayMemorySearchRow
		err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
			var err error
			page, err = tx.SearchCorpus(ctx, []string{project}, after, 100)
			return err
		})
		if err != nil {
			return nil, err
		}
		if len(page) == 0 {
			return result, nil
		}
		for _, row := range page {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			after = row.Record.ID
			if _, current := decodeSearchVector(row.Document, row.Record, identity); current {
				result.Skipped++
				continue
			}
			projection, _, err := projectSearchRecord(row.Record, time.Now())
			if err != nil {
				return nil, err
			}
			vector, err := model.Embed(ctx, row.Record.Content)
			if err != nil {
				return nil, fmt.Errorf("%w: %w", ErrSearchUnavailable, err)
			}
			encoded, err := encodeSearchVector(vector)
			if err != nil {
				return nil, fmt.Errorf("%w: %w", ErrSearchUnavailable, err)
			}
			document := storage.GatewayMemorySearchDocument{MemoryID: row.Record.ID, ServerRevision: row.Record.ServerRevision, ProjectionVersion: searchProjectionVersion, ModelIdentity: identity, Dimension: searchDimension, Vector: encoded}
			segments := make([]storage.GatewayMemorySearchSegment, 0)
			for _, segment := range ProjectSearchSegments(projection) {
				segments = append(segments, storage.GatewayMemorySearchSegment{Ordinal: segment.Ordinal, HeadingPath: segment.HeadingPath, Searchable: segment.Searchable})
			}
			published := false
			err = store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
				var err error
				published, err = tx.ReplaceMemorySearch(ctx, project, document, segments)
				return err
			})
			if err != nil {
				return nil, err
			}
			if published {
				result.Indexed++
			} else {
				result.Conflicts++
			}
		}
	}
}

// HybridSearch reads lexical and vector candidates with current canonical
// records in one snapshot. Missing/stale projections are refreshed once using
// installed models. It never downloads models or falls back to lexical-only
// results, and concurrent writes that prevent readiness remain explicit errors.
func HybridSearch(ctx context.Context, store *storage.Store, project string, request RetrievalRequest) (*RetrievalResponse, error) {
	if err := ValidateRetrievalRequest(request); err != nil {
		return nil, err
	}
	project, err := retrievalProject(ctx, store, project)
	if err != nil {
		return nil, err
	}
	engine, err := openSearchInference(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrSearchUnavailable, err)
	}
	defer engine.Close()
	return retrieveWithModel(ctx, store, project, request, engine)
}

func retrieveWithModel(ctx context.Context, store *storage.Store, project string, request RetrievalRequest, model retrievalModel) (*RetrievalResponse, error) {
	result, err := hybridSearchWithModel(ctx, store, project, request, model)
	if !errors.Is(err, ErrSearchIndexIncomplete) {
		return result, err
	}
	rebuilt, err := rebuildCorpusWithModel(ctx, store, project, model)
	if err != nil {
		return nil, err
	}
	if rebuilt.Conflicts != 0 {
		return nil, ErrSearchIndexIncomplete
	}
	return hybridSearchWithModel(ctx, store, project, request, model)
}

func hybridSearchWithModel(ctx context.Context, store *storage.Store, project string, request RetrievalRequest, model retrievalModel) (*RetrievalResponse, error) {
	if err := ValidateRetrievalRequest(request); err != nil {
		return nil, err
	}
	limit := request.Limit
	if limit == 0 {
		limit = 10
	}
	candidateLimit := 3 * limit
	queryVector, err := model.Embed(ctx, request.Query)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrSearchUnavailable, err)
	}
	if _, err := encodeSearchVector(queryVector); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrSearchUnavailable, err)
	}
	identity := searchModelIdentity()
	var rows []storage.GatewayMemorySearchRow
	var hits []storage.GatewayMemoryLexicalHit
	err = store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		scopes, err := retrievalScopes(ctx, tx, project)
		if err != nil {
			return err
		}
		after := ""
		for {
			page, err := tx.SearchCorpus(ctx, scopes, after, 100)
			if err != nil {
				return err
			}
			if len(page) == 0 {
				break
			}
			for _, row := range page {
				if _, current := decodeSearchVector(row.Document, row.Record, identity); !current {
					return ErrSearchIndexIncomplete
				}
			}
			rows = append(rows, page...)
			after = page[len(page)-1].Record.ID
		}
		if query, ok := PrepareFTSQuery(request.Query); ok {
			var err error
			hits, err = tx.SearchLexical(ctx, scopes, query, searchProjectionVersion, identity, 8*candidateLimit)
			if err != nil && !malformedFTSQuery(err) {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	embeddings := make([]Embedding, 0, len(rows))
	records := make(map[string]storage.GatewayMemory, len(rows))
	documents := make(map[string]SearchDocument, len(rows))
	metadata := make(map[string]ScopedResult, len(rows))
	now := time.Now()
	corpusKey := sha256.New() // rows arrive in ID order
	for _, row := range rows {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		vector, _ := decodeSearchVector(row.Document, row.Record, identity)
		embeddings = append(embeddings, Embedding{ID: row.Record.ID, Vector: vector})
		records[row.Record.ID] = row.Record
		document, state, key, err := cachedSearchRecord(row.Record, now)
		if err != nil {
			return nil, err
		}
		corpusKey.Write(key[:])
		metadata[row.Record.ID] = state
		documents[row.Record.ID] = document
	}
	if project != GlobalScopeIdent {
		// A project search reads every gateway scope, so anything it did not
		// read no longer exists.
		pruneSearchProjections(records)
	}
	fused := ReciprocalRankFusion(collapseLexicalHits(hits, candidateLimit), VectorSearch(queryVector, embeddings, candidateLimit), candidateLimit)
	filter := SearchFilter{OnlyProject: request.OnlyProject, ConceptType: request.ConceptType, Tag: request.Tag}
	filtered := fused[:0]
	for _, match := range fused {
		if visibleSearchResult(metadata[match.ID], filter) {
			filtered = append(filtered, match)
		}
	}
	fused = filtered
	if searchRerankEnabled(request) && len(fused) > 0 {
		texts := make([]string, len(fused))
		for i, match := range fused {
			document := documents[match.ID]
			texts[i] = strings.Join([]string{document.Title, document.Description, document.ConceptType, strings.Join(document.Tags, " "), document.Body}, "\n")
		}
		scores, err := model.Rerank(ctx, request.Query, texts)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err == nil && validRerankScores(scores, len(fused)) {
			for i := range fused {
				fused[i].Score = scores[i]
			}
			sort.SliceStable(fused, func(i, j int) bool { return fused[i].Score > fused[j].Score })
		}
	}
	scoped := make([]ScopedResult, 0, len(fused))
	for _, match := range fused {
		state := metadata[match.ID]
		state.RankedResult = match
		scoped = append(scoped, state)
	}
	graphDepth := 1
	if request.GraphDepth != nil {
		graphDepth = min(*request.GraphDepth, 2)
	}
	if graphDepth > 0 && len(scoped) > 0 {
		currentRecords := make([]storage.GatewayMemory, 0, len(records))
		for _, record := range records {
			currentRecords = append(currentRecords, record)
		}
		// A global search reads only global records; projecting them directly
		// leaves the all-scope edges of project searches in place.
		var edges []GraphEdge
		var graphErr error
		if project == GlobalScopeIdent {
			edges, graphErr = projectCurrentGraphEdges(ctx, currentRecords)
		} else {
			edges, graphErr = cachedGraphEdges(ctx, [sha256.Size]byte(corpusKey.Sum(nil)), currentRecords)
		}
		if graphErr == nil {
			if expanded, expandErr := ExpandGraphNeighbors(ctx, scoped, metadata, edges, GraphOptions{Depth: graphDepth, Limit: limit, Filter: filter}); expandErr == nil {
				scoped = expanded
			}
		}
	}
	boostProject := project
	if boostProject == GlobalScopeIdent {
		boostProject = ""
	}
	boosts := DefaultScopeBoosts(boostProject)
	if request.NoProjectBoost {
		boosts = ScopeBoosts{ProjectFactor: 1, GlobalFactor: 1}
	}
	scoped = ApplyVisibilityAndBoosts(scoped, filter, boosts)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	response := &RetrievalResponse{ProjectIdent: project, ModelIdentity: identity, Results: []RetrievalResult{}}
	for _, match := range scoped[:min(limit, len(scoped))] {
		result := RetrievalResult{Memory: records[match.ID], Score: match.Score, BM25Rank: match.BM25Rank, VectorRank: match.VectorRank}
		if match.GraphRelation != "" {
			relation, distance := match.GraphRelation, match.GraphDistance
			result.GraphRelation, result.GraphDistance = &relation, &distance
		}
		response.Results = append(response.Results, result)
	}
	return response, nil
}

func collapseLexicalHits(hits []storage.GatewayMemoryLexicalHit, limit int) []ScoredID {
	best := make(map[string]float32)
	for _, hit := range hits {
		score := -float32(hit.Score)
		if old, exists := best[hit.ID]; !exists || score > old {
			best[hit.ID] = score
		}
	}
	results := make([]ScoredID, 0, len(best))
	for id, score := range best {
		results = append(results, ScoredID{ID: id, Score: score})
	}
	sort.Slice(results, func(i, j int) bool {
		if results[i].Score == results[j].Score {
			return results[i].ID < results[j].ID
		}
		return results[i].Score > results[j].Score
	})
	return results[:min(limit, len(results))]
}

func malformedFTSQuery(err error) bool {
	message := err.Error()
	return strings.Contains(message, "fts5: syntax error") || strings.Contains(message, "unterminated string")
}

func validRerankScores(scores []float32, count int) bool {
	if len(scores) != count {
		return false
	}
	for _, score := range scores {
		if math.IsNaN(float64(score)) || math.IsInf(float64(score), 0) {
			return false
		}
	}
	return true
}

func searchRerankEnabled(request RetrievalRequest) bool {
	if request.Rerank != nil {
		return *request.Rerank
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("MEMORY_RERANK"))) {
	case "0", "false", "off", "no", "n":
		return false
	default:
		return true
	}
}

func projectSearchRecord(record storage.GatewayMemory, now time.Time) (SearchDocument, ScopedResult, error) {
	document, state, staleAfter, err := projectSearchState(record)
	state.Stale = err == nil && IsStale(staleAfter, now)
	return document, state, err
}

// projectSearchState derives everything about a record that does not depend
// on the time of the search. Verifying the stored snapshot dominates its cost.
func projectSearchState(record storage.GatewayMemory) (SearchDocument, ScopedResult, string, error) {
	document := SearchDocument{Body: record.Content, Tags: record.Tags, ConceptType: record.MemoryType}
	state := ScopedResult{ProjectIdent: record.ProjectIdent, ConceptType: record.MemoryType, Tags: record.Tags}
	var err error
	state.Superseded, err = importedSuperseded(record)
	if err != nil {
		return document, state, "", fmt.Errorf("invalid imported memory lifecycle: %w", err)
	}
	if len(record.OKF) == 0 {
		return document, state, "", nil
	}
	var envelope struct {
		Document string `json:"document"`
	}
	if err := json.Unmarshal(record.OKF, &envelope); err != nil {
		return document, state, "", fmt.Errorf("invalid memory search OKF envelope: %w", err)
	}
	concept, err := semanticParseConcept(envelope.Document)
	if err != nil {
		// Older pushes could store an unreadable document. Index the canonical fields.
		return document, state, "", nil
	}
	text := func(key string) string { value, _ := concept.fields[key].(string); return value }
	document.Title, document.Description, document.ConceptType = text("title"), text("description"), text("type")
	// Gateway records permit independent edits to their body and tags. Those
	// canonical fields remain authoritative; the stored OKF snapshot supplies
	// concept metadata, never an older body/tag projection.
	state.ConceptType = document.ConceptType
	state.Deprecated = text("status") == "deprecated"
	return document, state, text("stale_after"), nil
}

// searchProjections keeps the derived state of unchanged records between
// searches. Deriving it verifies and renders each stored snapshot, which
// otherwise costs every search a pass over the whole authorized corpus. An
// entry is reused only while every stored field it was derived from is equal.
var searchProjections struct {
	sync.Mutex
	records  map[string]searchProjection
	edgesKey [sha256.Size]byte
	edges    []GraphEdge
}

type searchProjection struct {
	key        [sha256.Size]byte
	document   SearchDocument
	state      ScopedResult
	staleAfter string
}

func searchRecordKey(record storage.GatewayMemory) [sha256.Size]byte {
	hash := sha256.New()
	put := func(field []byte) {
		_ = binary.Write(hash, binary.LittleEndian, uint64(len(field)))
		hash.Write(field)
	}
	concept := []byte(nil)
	if record.ConceptHash != nil {
		concept = []byte("=" + *record.ConceptHash)
	}
	for _, field := range [][]byte{
		[]byte(record.ID), []byte(record.ProjectIdent), []byte(strconv.FormatInt(record.ServerRevision, 10)),
		[]byte(record.Content), []byte(record.ContentHash), []byte(record.MemoryType), concept,
		record.OKF, gatewayMemoryProvenance(record.Provenance), []byte(strconv.Itoa(len(record.Tags))),
	} {
		put(field)
	}
	for _, tag := range record.Tags {
		put([]byte(tag))
	}
	return [sha256.Size]byte(hash.Sum(nil))
}

func cachedSearchRecord(record storage.GatewayMemory, now time.Time) (SearchDocument, ScopedResult, [sha256.Size]byte, error) {
	key := searchRecordKey(record)
	searchProjections.Lock()
	cached, found := searchProjections.records[record.ID]
	searchProjections.Unlock()
	if !found || cached.key != key {
		document, state, staleAfter, err := projectSearchState(record)
		if err != nil {
			return document, state, key, err
		}
		cached = searchProjection{key: key, document: document, state: state, staleAfter: staleAfter}
		searchProjections.Lock()
		if searchProjections.records == nil {
			searchProjections.records = make(map[string]searchProjection)
		}
		searchProjections.records[record.ID] = cached
		searchProjections.Unlock()
	}
	cached.state.Stale = IsStale(cached.staleAfter, now)
	return cached.document, cached.state, key, nil
}

func pruneSearchProjections(current map[string]storage.GatewayMemory) {
	searchProjections.Lock()
	defer searchProjections.Unlock()
	for id := range searchProjections.records {
		if _, exists := current[id]; !exists {
			delete(searchProjections.records, id)
		}
	}
}

// cachedGraphEdges reuses the edge projection of an unchanged corpus. Callers
// treat the returned edges as read-only.
func cachedGraphEdges(ctx context.Context, corpusKey [sha256.Size]byte, records []storage.GatewayMemory) ([]GraphEdge, error) {
	searchProjections.Lock()
	edges, found := searchProjections.edges, searchProjections.edges != nil && searchProjections.edgesKey == corpusKey
	searchProjections.Unlock()
	if found {
		return edges, nil
	}
	edges, err := projectCurrentGraphEdges(ctx, records)
	if err != nil {
		return nil, err
	}
	if edges == nil {
		edges = []GraphEdge{}
	}
	searchProjections.Lock()
	searchProjections.edgesKey, searchProjections.edges = corpusKey, edges
	searchProjections.Unlock()
	return edges, nil
}

func retrievalProject(ctx context.Context, store *storage.Store, project string) (string, error) {
	project, found, err := ResolveProject(ctx, store, project)
	if err != nil {
		return "", err
	}
	if !found {
		return "", fmt.Errorf("%w: select an existing gateway memory scope", ErrSearchRequest)
	}
	return project, nil
}

// The authenticated gateway exposes the same project inventory through its
// memory discovery API. Never add local databases or infer projects from paths.
func retrievalScopes(ctx context.Context, tx *storage.GatewayMemoryTx, project string) ([]string, error) {
	scopes := []string{project}
	if project == GlobalScopeIdent {
		return scopes, nil
	}
	projects, err := tx.ProjectRows(ctx)
	if err != nil {
		return nil, err
	}
	for _, other := range projects {
		if other.ProjectIdent != project && other.MemoryCount > 0 {
			scopes = append(scopes, other.ProjectIdent)
		}
	}
	return scopes, nil
}

// currentSuperseded reports whether listing hides a record, reusing the search
// projection of an unchanged record when one exists.
func currentSuperseded(record storage.GatewayMemory) (bool, error) {
	key := searchRecordKey(record)
	searchProjections.Lock()
	cached, found := searchProjections.records[record.ID]
	searchProjections.Unlock()
	if found && cached.key == key {
		return cached.state.Superseded, nil
	}
	return importedSuperseded(record)
}
