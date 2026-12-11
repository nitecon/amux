// Package memory contains memory domain behavior shared by CLI, MCP, and
// provider recall adapters.
package memory

import (
	"math"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Portions of the segmentation, vector ranking, fusion, and score adjustment
// algorithms below are translated from nitecon/agent-memory v1.13.11
// (b8b609ba1ee7865f799fda8759a689377fd8ba89):
// https://github.com/nitecon/agent-memory/blob/b8b609ba1ee7865f799fda8759a689377fd8ba89/memory/src/search/index.rs
// https://github.com/nitecon/agent-memory/blob/b8b609ba1ee7865f799fda8759a689377fd8ba89/memory/src/search/vector.rs
// https://github.com/nitecon/agent-memory/blob/b8b609ba1ee7865f799fda8759a689377fd8ba89/memory/src/search/fusion.rs
// https://github.com/nitecon/agent-memory/blob/b8b609ba1ee7865f799fda8759a689377fd8ba89/memory/src/search/mod.rs
// https://github.com/nitecon/agent-memory/blob/b8b609ba1ee7865f799fda8759a689377fd8ba89/memory/src/search/bm25.rs
// The upstream project declares Apache-2.0; see
// https://github.com/nitecon/agent-memory/blob/v1.13.11/LICENSE.
// Equal-score fusion ties were unspecified by upstream HashMap iteration;
// this translation preserves first-seen order for deterministic Go results.

const (
	shortBodyChars  = 1200
	maxSegmentChars = 1600
	maxSegments     = 64
	fusionK         = 60.0

	GlobalScopeIdent = "__global__"
	ProjectBoost     = 1.5
	GlobalBoost      = 1.25
	StaleFactor      = 0.9
)

// PrepareFTSQuery returns the pinned lexical query, or false when the lexical
// channel has no query. Callers still run semantic embedding in either case.
// The result can be invalid FTS syntax (for example a lone AND); the search
// caller must treat a MATCH syntax error as an empty lexical result.
func PrepareFTSQuery(query string) (string, bool) {
	query = strings.TrimSpace(query)
	if query == "" || strings.ContainsRune(query, '\x00') || utf8.RuneCountInString(query) > 4096 {
		return "", false
	}
	tokens := strings.Fields(query)
	if len(tokens) > 64 {
		tokens = tokens[:64]
	}
	for i, token := range tokens {
		plain := true
		for _, r := range token {
			if r != '_' && !unicode.IsLetter(r) && !unicode.IsNumber(r) && !unicode.Is(unicode.Other_Alphabetic, r) {
				plain = false
				break
			}
		}
		if !plain {
			tokens[i] = "\"" + strings.ReplaceAll(token, "\"", "\"\"") + "\""
		}
	}
	return strings.Join(tokens, " "), true
}

// IsStale reproduces the pinned RFC3339 lifecycle check. Empty, invalid, and
// future timestamps are not stale; an expiry at now is stale.
func IsStale(staleAfter string, now time.Time) bool {
	if staleAfter == "" {
		return false
	}
	expires, err := time.Parse(time.RFC3339Nano, staleAfter)
	return err == nil && !expires.After(now)
}

// Segment is one rebuildable lexical-search view of a memory body.
type Segment struct {
	Ordinal     int
	HeadingPath *string
	Body        string
}

// SearchDocument supplies the metadata used by the pinned FTS segment
// projection. OKF parsing and persistence stay with the owning package.
type SearchDocument struct {
	Title       string
	Description string
	ConceptType string
	Tags        []string
	Body        string
}

// SearchableSegment is the flattened lexical-index projection of one segment.
type SearchableSegment struct {
	Segment
	Searchable string
}

// ProjectSearchSegments applies the pinned segment projection: title,
// description, concept type, space-joined tags, heading path, and body joined
// with newlines. It accepts already-parsed OKF metadata and performs no I/O.
func ProjectSearchSegments(document SearchDocument) []SearchableSegment {
	segments := SegmentMarkdown(document.Body)
	tags := strings.Join(document.Tags, " ")
	results := make([]SearchableSegment, 0, len(segments))
	for _, segment := range segments {
		headingPath := ""
		if segment.HeadingPath != nil {
			headingPath = *segment.HeadingPath
		}
		searchable := strings.Join([]string{
			document.Title,
			document.Description,
			document.ConceptType,
			tags,
			headingPath,
			segment.Body,
		}, "\n")
		results = append(results, SearchableSegment{Segment: segment, Searchable: searchable})
	}
	return results
}

// SegmentMarkdown reproduces the pinned segment projection for ordinary UTF-8
// Markdown. Short bodies remain byte-for-byte unchanged. Long bodies split
// only on ATX headings, then into bounded Unicode code-point chunks.
func SegmentMarkdown(body string) []Segment {
	if utf8.RuneCountInString(body) <= shortBodyChars {
		return []Segment{{Ordinal: 0, Body: body}}
	}

	type section struct {
		headingPath *string
		body        string
	}
	sections := make([]section, 0)
	headings := make([]string, 0, 6)
	var current strings.Builder
	var currentPath *string
	for _, line := range markdownLines(body) {
		trimmed := strings.TrimLeftFunc(line, unicode.IsSpace)
		runes := []rune(trimmed)
		hashCount := 0
		for hashCount < len(runes) && runes[hashCount] == '#' {
			hashCount++
		}
		isHeading := hashCount >= 1 && hashCount <= 6 && hashCount < len(runes) && unicode.IsSpace(runes[hashCount])
		if isHeading {
			if strings.TrimSpace(current.String()) != "" {
				sections = append(sections, section{headingPath: currentPath, body: strings.TrimSpace(current.String())})
				current.Reset()
			}
			if len(headings) > hashCount-1 {
				headings = headings[:hashCount-1]
			}
			headings = append(headings, strings.TrimSpace(string(runes[hashCount:])))
			path := strings.Join(headings, " / ")
			currentPath = &path
		}
		current.WriteString(line)
		current.WriteByte('\n')
	}
	if strings.TrimSpace(current.String()) != "" {
		sections = append(sections, section{headingPath: currentPath, body: strings.TrimSpace(current.String())})
	}
	if len(sections) == 0 {
		sections = append(sections, section{body: body})
	}

	segments := make([]Segment, 0)
	for _, item := range sections {
		runes := []rune(item.body)
		for start := 0; start < len(runes); start += maxSegmentChars {
			if len(segments) >= maxSegments {
				return segments
			}
			end := min(start+maxSegmentChars, len(runes))
			segments = append(segments, Segment{
				Ordinal:     len(segments),
				HeadingPath: item.headingPath,
				Body:        string(runes[start:end]),
			})
		}
	}
	return segments
}

// markdownLines mirrors Rust str::lines: split on LF and CRLF, omit a final
// terminator, and retain a bare CR as content.
func markdownLines(text string) []string {
	if text == "" {
		return nil
	}
	lines := strings.Split(text, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	for i := range lines {
		lines[i] = strings.TrimSuffix(lines[i], "\r")
	}
	return lines
}

// CosineSimilarity matches the pinned vector scoring formula. A zero-norm
// vector has similarity zero.
func CosineSimilarity(a, b []float32) float32 {
	var dot, normA2, normB2 float32
	for _, value := range a {
		normA2 += value * value
	}
	for _, value := range b {
		normB2 += value * value
	}
	for i := 0; i < min(len(a), len(b)); i++ {
		dot += a[i] * b[i]
	}
	if normA2 == 0 || normB2 == 0 {
		return 0
	}
	return dot / (float32(math.Sqrt(float64(normA2))) * float32(math.Sqrt(float64(normB2))))
}

// Embedding is a stored vector paired with its canonical memory ID.
type Embedding struct {
	ID     string
	Vector []float32
}

// ScoredID is an ID and its score in one retrieval channel.
type ScoredID struct {
	ID    string
	Score float32
}

// VectorSearch cosine-ranks the supplied vectors and returns at most limit.
// Equal scores retain the input order, matching the pinned stable slice sort.
func VectorSearch(query []float32, embeddings []Embedding, limit int) []ScoredID {
	if limit <= 0 {
		return []ScoredID{}
	}
	results := make([]ScoredID, 0, len(embeddings))
	for _, embedding := range embeddings {
		results = append(results, ScoredID{ID: embedding.ID, Score: CosineSimilarity(query, embedding.Vector)})
	}
	sort.SliceStable(results, func(i, j int) bool { return results[i].Score > results[j].Score })
	if len(results) > limit {
		results = results[:limit]
	}
	return results
}

// RankedResult carries the fused score and zero-based source-list ranks.
type RankedResult struct {
	ID         string
	Score      float32
	BM25Rank   *int
	VectorRank *int
}

// ReciprocalRankFusion applies the pinned RRF formula with k=60. Ties retain
// first-seen order (BM25 list, then vector-only IDs) for deterministic output.
func ReciprocalRankFusion(bm25Results, vectorResults []ScoredID, limit int) []RankedResult {
	if limit <= 0 {
		return []RankedResult{}
	}
	results := make([]RankedResult, 0, len(bm25Results)+len(vectorResults))
	positions := make(map[string]int, len(bm25Results)+len(vectorResults))
	add := func(matches []ScoredID, bm25 bool) {
		for rank, match := range matches {
			index, ok := positions[match.ID]
			if !ok {
				index = len(results)
				positions[match.ID] = index
				results = append(results, RankedResult{ID: match.ID})
			}
			result := &results[index]
			result.Score += 1 / (fusionK + float32(rank) + 1)
			rankCopy := rank
			if bm25 {
				result.BM25Rank = &rankCopy
			} else {
				result.VectorRank = &rankCopy
			}
		}
	}
	add(bm25Results, true)
	add(vectorResults, false)
	sort.SliceStable(results, func(i, j int) bool { return results[i].Score > results[j].Score })
	if len(results) > limit {
		results = results[:limit]
	}
	return results
}

// ScopeBoosts controls the post-retrieval score multipliers. An empty current
// project disables only that boost; the global scope boost remains enabled.
type ScopeBoosts struct {
	CurrentProject string
	GlobalProject  string
	ProjectFactor  float32
	GlobalFactor   float32
}

// DefaultScopeBoosts returns the pinned defaults: 1.5 for the current project
// and 1.25 for global memories, using the reserved __global__ ident.
func DefaultScopeBoosts(currentProject string) ScopeBoosts {
	return ScopeBoosts{
		CurrentProject: currentProject,
		GlobalProject:  GlobalScopeIdent,
		ProjectFactor:  ProjectBoost,
		GlobalFactor:   GlobalBoost,
	}
}

// ScopedResult adds the lifecycle and project fields used after ranking.
type ScopedResult struct {
	RankedResult
	ProjectIdent  string
	ConceptType   string
	Tags          []string
	Stale         bool
	Superseded    bool
	Deprecated    bool
	GraphRelation string
	GraphDistance int
}

// SearchFilter is the exact post-load filtering surface used by the pinned
// retrieval path. Empty fields mean no corresponding hard filter.
type SearchFilter struct {
	OnlyProject string
	ConceptType string
	Tag         string
}

// ApplyVisibilityAndBoosts removes superseded/deprecated results and results
// outside the requested project/type/tag, applies the stale penalty and pinned scope
// multipliers, then re-sorts when at least one multiplier is active. With both
// multipliers equal to 1 it preserves input order, as the source does.
func ApplyVisibilityAndBoosts(results []ScopedResult, filter SearchFilter, boosts ScopeBoosts) []ScopedResult {
	visible := make([]ScopedResult, 0, len(results))
	for _, result := range results {
		if !visibleSearchResult(result, filter) {
			continue
		}
		if result.Stale {
			result.Score *= StaleFactor
		}
		visible = append(visible, result)
	}
	projectFactor := boosts.ProjectFactor
	globalFactor := boosts.GlobalFactor
	projectActive := boosts.CurrentProject != "" && projectFactor != 1
	globalActive := boosts.GlobalProject != "" && globalFactor != 1
	if !projectActive && !globalActive {
		return visible
	}
	for i := range visible {
		if visible[i].ProjectIdent == boosts.CurrentProject && boosts.CurrentProject != "" {
			if projectActive {
				visible[i].Score *= projectFactor
			}
		} else if visible[i].ProjectIdent == boosts.GlobalProject && globalActive {
			visible[i].Score *= globalFactor
		}
	}
	sort.SliceStable(visible, func(i, j int) bool { return visible[i].Score > visible[j].Score })
	return visible
}

func visibleSearchResult(result ScopedResult, filter SearchFilter) bool {
	return !result.Deprecated && !result.Superseded &&
		(filter.OnlyProject == "" || result.ProjectIdent == filter.OnlyProject) &&
		(filter.ConceptType == "" || result.ConceptType == filter.ConceptType) &&
		(filter.Tag == "" || hasTag(result.Tags, filter.Tag))
}

func hasTag(tags []string, expected string) bool {
	for _, tag := range tags {
		if tag == expected {
			return true
		}
	}
	return false
}
