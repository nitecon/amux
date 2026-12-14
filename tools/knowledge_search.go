// Knowledge segmentation and ranking follow agent-tools v2.0.0 (Apache-2.0).
package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nitecon/amux/storage"
)

// KnowledgeSearchOptions contains the pinned optional resource filters.
// A non-nil empty value remains an explicit filter.
type KnowledgeSearchOptions struct {
	Namespace, Kind, Status, Origin, Path, Language, Relation *string
	Limit                                                     int
}

// KnowledgeSearchResult contains the best matching segment for one resource.
type KnowledgeSearchResult struct {
	Resource      KnowledgeResource
	Heading, Text string
	RankMicros    int64
}

type knowledgeSegment struct {
	resource, ordinal    int
	title, heading, text string
}

func knowledgeAuthorityRank(authority string) int {
	switch authority {
	case "repository":
		return 0
	case "gateway":
		return 1
	default:
		return 2
	}
}

func knowledgeStatusRank(status string) int {
	switch status {
	case "stable":
		return 0
	case "draft":
		return 1
	default:
		return 2
	}
}

// Search uses a short-lived FTS index of all current snapshot segments. Filters
// apply after matching so they never change SQLite's corpus-wide BM25 scores.
// Git history and obsolete source versions do not contribute to current scores.
func (snapshot *KnowledgeSnapshot) Search(ctx context.Context, query string, options KnowledgeSearchOptions) ([]KnowledgeSearchResult, error) {
	if options.Limit < 0 {
		return nil, fmt.Errorf("knowledge search limit must be nonnegative")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	result := []KnowledgeSearchResult{}
	if strings.TrimSpace(query) == "" || options.Limit == 0 {
		return result, nil
	}
	var segments []knowledgeSegment
	var rows []storage.KnowledgeSearchSegment
	for i, resource := range snapshot.Resources {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !resource.HasDocument {
			continue
		}
		var resourceSegments []knowledgeSegment
		if len(resource.Metadata) > 0 {
			var err error
			resourceSegments, err = importedKnowledgeSegments(resource.Metadata)
			if err != nil {
				return nil, fmt.Errorf("imported segments for %s: %w", resource.URI, err)
			}
		} else if resource.Document != nil || resource.Namespace == "docs" {
			if !utf8.ValidString(resource.Body) {
				return nil, fmt.Errorf("knowledge body is not UTF-8: %s", resource.URI)
			}
			resourceSegments = segmentKnowledgeMarkdown(resource.Body, resource.Title)
		}
		for _, segment := range resourceSegments {
			segment.resource = i
			segment.ordinal = len(segments)
			segments = append(segments, segment)
			rows = append(rows, storage.KnowledgeSearchSegment{ID: int64(len(segments)), Title: segment.title, Heading: segment.heading, Text: segment.text})
		}
	}
	hits, err := storage.SearchKnowledgeScratch(ctx, rows, quoteHyphenatedKnowledgeTerms(query))
	if err != nil {
		return nil, err
	}
	type chosen struct {
		segment knowledgeSegment
		rank    float64
	}
	best := map[int]chosen{}
	for _, hit := range hits {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if hit.ID < 1 || hit.ID > int64(len(segments)) {
			return nil, fmt.Errorf("invalid knowledge scratch row")
		}
		segment := segments[hit.ID-1]
		resource := snapshot.Resources[segment.resource]
		if !snapshot.matchesKnowledgeFilter(resource, options) {
			continue
		}
		prior, ok := best[segment.resource]
		if !ok || hit.Rank < prior.rank || hit.Rank == prior.rank && segment.ordinal < prior.segment.ordinal {
			best[segment.resource] = chosen{segment, hit.Rank}
		}
	}
	type ranked struct {
		result KnowledgeSearchResult
		rank   float64
	}
	selected := make([]ranked, 0, len(best))
	for i, hit := range best {
		selected = append(selected, ranked{KnowledgeSearchResult{Resource: snapshot.Resources[i], Heading: hit.segment.heading, Text: hit.segment.text, RankMicros: int64(hit.rank * 1_000_000)}, hit.rank})
	}
	sort.Slice(selected, func(i, j int) bool {
		a, b := selected[i], selected[j]
		if ar, br := knowledgeAuthorityRank(a.result.Resource.Authority), knowledgeAuthorityRank(b.result.Resource.Authority); ar != br {
			return ar < br
		}
		if ar, br := knowledgeStatusRank(a.result.Resource.Status), knowledgeStatusRank(b.result.Resource.Status); ar != br {
			return ar < br
		}
		if a.rank != b.rank {
			return a.rank < b.rank
		}
		return a.result.Resource.URI < b.result.Resource.URI
	})
	for i, item := range selected {
		if i >= options.Limit {
			break
		}
		result = append(result, item.result)
	}
	return result, nil
}

// quoteHyphenatedKnowledgeTerms turns an unquoted term with an interior
// hyphen, such as x-agent-memory-producer, into an FTS5 phrase. FTS5 does not
// allow '-' inside a bareword and otherwise parses such a term as a column
// filter. Only a term of FTS5 bareword characters and interior hyphens is
// rewritten, so other punctuation still reaches SQLite and is rejected. Only
// the term itself is quoted: an initial-token '^' and a prefix
// '*' stay outside the phrase. Quoted strings, column filters and other MATCH
// syntax, including its errors, stay raw.
func quoteHyphenatedKnowledgeTerms(query string) string {
	var out strings.Builder
	quoted := false
	term := func(word string) {
		anchor := strings.HasPrefix(word, "^")
		body := strings.TrimPrefix(word, "^")
		prefix := strings.HasSuffix(body, "*")
		body = strings.TrimSuffix(body, "*")
		if !hyphenatedKnowledgeBareword(body) {
			out.WriteString(word)
			return
		}
		if anchor {
			out.WriteByte('^')
		}
		out.WriteString(`"` + body + `"`)
		if prefix {
			out.WriteByte('*')
		}
	}
	start := -1
	for i, r := range query {
		boundary := quoted || r == '"' || r == '(' || r == ')' || r == '{' || r == '}' || r == '+' || unicode.IsSpace(r)
		if !boundary {
			if start < 0 {
				start = i
			}
			continue
		}
		if start >= 0 {
			term(query[start:i])
			start = -1
		}
		if r == '"' {
			quoted = !quoted
		}
		out.WriteRune(r)
	}
	if start >= 0 {
		term(query[start:])
	}
	return out.String()
}

// hyphenatedKnowledgeBareword reports whether term is FTS5 bareword
// characters (letters, digits, '_', non-ASCII) joined by interior hyphens.
func hyphenatedKnowledgeBareword(term string) bool {
	if !strings.Contains(term, "-") || strings.HasPrefix(term, "-") || strings.HasSuffix(term, "-") {
		return false
	}
	for _, r := range term {
		if r != '-' && r != '_' && r < utf8.RuneSelf && !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

// Imported producer segments are source data. Their text may deliberately
// differ from the version body and must not be regenerated from it.
func importedKnowledgeSegments(raw json.RawMessage) ([]knowledgeSegment, error) {
	var source knowledgeGitResource
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&source); err != nil {
		return nil, err
	}
	table, ok := source.Tables["content_segments"]
	if !ok || source.ActiveVersion == nil {
		return nil, fmt.Errorf("missing current source segment table")
	}
	type entry struct {
		segment     knowledgeSegment
		ordinal, id int64
	}
	var entries []entry
	for _, cells := range table.Rows {
		row, err := importedCells(table, cells)
		if err != nil {
			return nil, err
		}
		version, err := importedNullableInt(row, "resource_version_id")
		if err != nil || version == nil || *version != *source.ActiveVersion {
			return nil, fmt.Errorf("segment has invalid source version")
		}
		ordinal, err := importedNullableInt(row, "ordinal")
		if err != nil || ordinal == nil {
			return nil, fmt.Errorf("segment has invalid ordinal")
		}
		id, err := importedNullableInt(row, "id")
		if err != nil || id == nil {
			return nil, fmt.Errorf("segment has invalid ID")
		}
		text, err := importedText(row, "text")
		if err != nil {
			return nil, err
		}
		optional := func(key string) (string, error) {
			cell, ok := row[key]
			if !ok {
				return "", fmt.Errorf("segment lacks %s", key)
			}
			if cell.Type == "null" && cell.Value == nil {
				return "", nil
			}
			return importedText(row, key)
		}
		title, err := optional("title")
		if err != nil {
			return nil, err
		}
		heading, err := optional("heading_path")
		if err != nil {
			return nil, err
		}
		entries = append(entries, entry{knowledgeSegment{title: title, heading: heading, text: text}, *ordinal, *id})
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].ordinal != entries[j].ordinal {
			return entries[i].ordinal < entries[j].ordinal
		}
		return entries[i].id < entries[j].id
	})
	segments := make([]knowledgeSegment, 0, len(entries))
	for _, item := range entries {
		segments = append(segments, item.segment)
	}
	return segments, nil
}

func (snapshot *KnowledgeSnapshot) matchesKnowledgeFilter(resource KnowledgeResource, options KnowledgeSearchOptions) bool {
	if options.Namespace != nil && resource.Namespace != *options.Namespace {
		return false
	}
	if options.Kind != nil && resource.Kind != *options.Kind {
		return false
	}
	if options.Status != nil && resource.Status != *options.Status {
		return false
	}
	if options.Origin != nil && resource.OriginID != *options.Origin && resource.OriginKind != *options.Origin {
		return false
	}
	// The pinned path/language clauses only join indexed file or symbol rows;
	// Markdown and OKF resources do not have those rows.
	if options.Path != nil || options.Language != nil {
		return false
	}
	if options.Relation != nil {
		for _, edge := range snapshot.graph.edges {
			if edge.kind == *options.Relation && (edge.source == resource.URI || edge.target == resource.URI) {
				return true
			}
		}
		return false
	}
	return true
}

// segmentKnowledgeMarkdown reproduces the pinned ATX/fence segmenter.
func segmentKnowledgeMarkdown(body, title string) []knowledgeSegment {
	type start struct {
		offset int
		title  string
	}
	starts := []start{{0, title}}
	offset := 0
	fenced := false
	for _, line := range strings.SplitAfter(body, "\n") {
		if line == "" {
			continue
		}
		trimmed := strings.TrimLeftFunc(line, unicode.IsSpace)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			fenced = !fenced
		} else if !fenced {
			hashes := 0
			for hashes < len(trimmed) && trimmed[hashes] == '#' {
				hashes++
			}
			if hashes >= 1 && hashes <= 6 && hashes < len(trimmed) && trimmed[hashes] == ' ' && offset != starts[len(starts)-1].offset {
				starts = append(starts, start{offset, strings.TrimSpace(trimmed[hashes+1:])})
			}
		}
		offset += len(line)
	}
	var result []knowledgeSegment
	for i, start := range starts {
		end := len(body)
		if i+1 < len(starts) {
			end = starts[i+1].offset
		}
		text := strings.TrimSpace(body[start.offset:end])
		if text != "" {
			result = append(result, knowledgeSegment{title: start.title, heading: start.title, text: text})
		}
	}
	return result
}
