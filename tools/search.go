// Search behavior is adapted from agent-tools v2.0.0 (Apache-2.0).
package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
)

// IndexGateway persists and retrieves a checkout's index through its gateway.
type IndexGateway interface {
	IndexWriter
	CodeIndex(context.Context, string, string) (*storage.CodeIndex, error)
}

type SearchOptions struct {
	Type                                          string
	File                                          *string
	Kind                                          *string
	Limit                                         int
	Namespace, Status, Origin, Language, Relation *string
}

// currentIndex builds a fresh local snapshot or publishes and verifies the
// matching gateway snapshot before using stored source positions.
func currentIndex(ctx context.Context, gateway IndexGateway, project, directory string) (*storage.CodeIndex, error) {
	return (CheckoutTools{}).currentIndex(ctx, gateway, project, directory)
}

func (ops CheckoutTools) currentIndex(ctx context.Context, gateway IndexGateway, project, directory string) (*storage.CodeIndex, error) {
	if gateway == nil {
		return localIndex(ctx, directory)
	}
	snapshot, err := ops.Index(ctx, gateway, project, directory)
	if err != nil {
		return nil, err
	}
	saved, err := gateway.CodeIndex(ctx, project, snapshot.CheckoutID)
	if err != nil {
		return nil, err
	}
	if saved == nil || saved.ProjectIdent != snapshot.ProjectIdent || saved.CheckoutID != snapshot.CheckoutID || saved.Repository != snapshot.Repository || saved.Revision != snapshot.Revision || saved.ParserVersion != snapshot.ParserVersion || saved.ContentFingerprint != snapshot.ContentFingerprint {
		return nil, fmt.Errorf("gateway code index changed during checkout indexing")
	}
	if err := ValidateCodeIndex(*saved, project, snapshot.Repository); err != nil {
		return nil, err
	}
	return saved, nil
}

func localIndex(ctx context.Context, directory string) (*storage.CodeIndex, error) {
	checkout, err := projectid.FromParts(directory, "")
	if err != nil {
		return nil, err
	}
	return buildIndex(ctx, "", checkout, "", true)
}

// Search searches the current checkout's stored symbol or file index.
func Search(ctx context.Context, gateway IndexGateway, project, directory, query string, options SearchOptions) (string, error) {
	return (CheckoutTools{}).Search(ctx, gateway, project, directory, query, options)
}

func (ops CheckoutTools) Search(ctx context.Context, gateway IndexGateway, project, directory, query string, options SearchOptions) (string, error) {
	kind := options.Type
	if kind == "" {
		kind = "symbol"
	}
	if kind != "symbol" && kind != "file" && kind != "knowledge" && kind != "all" {
		return "", fmt.Errorf("search type %q is not supported", kind)
	}
	if options.Limit < 0 {
		return "", fmt.Errorf("search limit must be nonnegative")
	}
	var index *storage.CodeIndex
	var out strings.Builder
	var knowledgeSnapshot *KnowledgeSnapshot
	var knowledgeMatches []KnowledgeSearchResult
	if kind == "knowledge" || kind == "all" {
		snapshot, err := ops.LoadKnowledgeSnapshot(ctx, gateway, project, directory, nil)
		if err != nil {
			return "", err
		}
		index = snapshot.index
		knowledgeSnapshot = snapshot
		knowledgeMatches, err = snapshot.Search(ctx, query, KnowledgeSearchOptions{Namespace: options.Namespace, Kind: options.Kind, Status: options.Status, Origin: options.Origin, Path: options.File, Language: options.Language, Relation: options.Relation, Limit: options.Limit})
		if err != nil {
			return "", err
		}
		for _, item := range knowledgeMatches {
			fmt.Fprintf(&out, "%-10s %-18s %s [%s:%s] %s\n", item.Resource.Namespace, item.Resource.Kind, item.Resource.URI, item.Resource.Status, item.Resource.Authority, item.Heading)
		}
		if kind == "knowledge" || options.Namespace != nil {
			recordKnowledgeSearchAccess(ctx, knowledgeSnapshot, knowledgeMatches)
			return out.String(), nil
		}
	} else {
		var err error
		index, err = ops.currentIndex(ctx, gateway, project, directory)
		if err != nil {
			return "", err
		}
	}
	file := ""
	if options.File != nil {
		file = *options.File
	}
	if kind == "symbol" {
		symbols, err := findIndexedSymbols(ctx, index, query, file, options.Kind, options.Limit)
		if err != nil {
			return "", err
		}
		for _, s := range symbols {
			fmt.Fprintf(&out, "%-10s %-30s %s:%d-%d\n", s.Kind, s.Name, s.File, s.StartLine, s.EndLine)
		}
		return out.String(), nil
	}
	if kind == "all" {
		symbols, err := findIndexedSymbols(ctx, index, query, file, options.Kind, options.Limit)
		if err != nil {
			return "", err
		}
		for _, symbol := range symbols {
			fmt.Fprintf(&out, "symbol     %s %s:%d %s\n", symbol.Kind, symbol.File, symbol.StartLine, symbol.Name)
		}
	}
	files, err := findIndexedFiles(ctx, index, query, options.Limit)
	if err != nil {
		return "", err
	}
	for _, name := range files {
		if kind == "all" {
			fmt.Fprintf(&out, "file       file               %s\n", name)
		} else {
			fmt.Fprintln(&out, name)
		}
	}
	if knowledgeSnapshot != nil {
		recordKnowledgeSearchAccess(ctx, knowledgeSnapshot, knowledgeMatches)
	}
	return out.String(), nil
}

func recordKnowledgeSearchAccess(ctx context.Context, snapshot *KnowledgeSnapshot, matches []KnowledgeSearchResult) {
	if snapshot == nil || len(matches) == 0 {
		return
	}
	uris := make([]string, 0, len(matches))
	for _, match := range matches {
		uris = append(uris, match.Resource.URI)
	}
	snapshot.recordKnowledgeAccess(ctx, uris)
}

func findIndexedFiles(ctx context.Context, index *storage.CodeIndex, query string, limit int) ([]string, error) {
	type match struct {
		path     string
		modified int64
	}
	var matches []match
	for _, file := range index.Files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !sqliteLike(file.Path, "%"+query+"%") {
			continue
		}
		matches = append(matches, match{file.Path, file.ModifiedAt})
	}
	sort.SliceStable(matches, func(i, j int) bool { return matches[i].modified > matches[j].modified })
	var out []string
	for i, m := range matches {
		if i >= limit {
			break
		}
		out = append(out, m.path)
	}
	return out, nil
}

func findIndexedSymbols(ctx context.Context, index *storage.CodeIndex, query, filePattern string, kind *string, limit int) ([]SymbolRecord, error) {
	var result []SymbolRecord
	for _, file := range index.Files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if filePattern != "" && !sqliteLike(file.Path, "%"+filePattern+"%") {
			continue
		}
		var symbols []SymbolRecord
		if err := json.Unmarshal(file.Symbols, &symbols); err != nil {
			return nil, fmt.Errorf("decode indexed symbols for %s: %w", file.Path, err)
		}
		for _, symbol := range symbols {
			if (kind == nil || symbol.Kind == *kind) && sqliteLike(symbol.Name, "%"+query+"%") {
				result = append(result, symbol)
			}
		}
	}
	rank := func(name string) int {
		if name == query {
			return 0
		}
		if sqliteLike(name, query+"%") {
			return 1
		}
		return 2
	}
	sort.SliceStable(result, func(i, j int) bool {
		a, b := rank(result[i].Name), rank(result[j].Name)
		if a != b {
			return a < b
		}
		return result[i].Name < result[j].Name
	})
	if len(result) > limit {
		result = result[:limit]
	}
	return result, nil
}

// SymbolLookup extracts an exact symbol from the highest-ranked index result.
func SymbolLookup(ctx context.Context, gateway IndexGateway, project, directory, name, kind string) (string, error) {
	return (CheckoutTools{}).SymbolLookup(ctx, gateway, project, directory, name, kind)
}

func (ops CheckoutTools) SymbolLookup(ctx context.Context, gateway IndexGateway, project, directory, name, kind string) (string, error) {
	index, err := ops.currentIndex(ctx, gateway, project, directory)
	if err != nil {
		return "", err
	}
	var checkout projectid.Identity
	if index.Repository == "" {
		checkout, err = projectid.FromParts(directory, "")
	} else {
		checkout, err = ops.git().Resolve(ctx, directory)
	}
	if err != nil {
		return "", err
	}
	if checkout.ID != index.CheckoutID || checkout.Upstream != index.Repository {
		return "", fmt.Errorf("checkout identity changed after indexing")
	}
	directory = checkout.Directory
	var kindFilter *string
	if kind != "" {
		kindFilter = &kind
	}
	matches, err := findIndexedSymbols(ctx, index, name, "", kindFilter, 10)
	if err != nil {
		return "", err
	}
	if len(matches) == 0 {
		return "", fmt.Errorf("Symbol '%s' not found in current checkout.\n", name)
	}
	first := matches[0]
	for _, file := range index.Files {
		if file.Path != first.File {
			continue
		}
		source, symbols, err := parseSymbols(ctx, directory, file.Path)
		if err != nil {
			return "", err
		}
		digest := sha256.Sum256([]byte(source))
		if hex.EncodeToString(digest[:]) != file.ContentHash {
			return "", fmt.Errorf("checkout file %s changed after indexing", file.Path)
		}
		for _, symbol := range symbols {
			if symbol.Name == name && (kind == "" || symbol.Kind == kind) {
				ops.ObserveKnowledgePaths(ctx, gateway, project, directory, []string{file.Path})
				return renderSymbol(source, symbol), nil
			}
		}
		var out strings.Builder
		for _, s := range matches {
			fmt.Fprintf(&out, "%s %s %s:%d-%d\n", s.Kind, s.Name, s.File, s.StartLine, s.EndLine)
		}
		return out.String(), nil
	}
	return "", fmt.Errorf("indexed symbol references missing file %s", first.File)
}

// sqliteLike implements SQLite LIKE: ASCII case-insensitive, % matches zero or
// more Unicode code points and _ matches one. NUL terminates SQLite strings.
func sqliteLike(value, pattern string) bool {
	value, _, _ = strings.Cut(value, "\x00")
	pattern, _, _ = strings.Cut(pattern, "\x00")
	text, pat := []rune(value), []rune(pattern)
	lower := func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}
	previous := make([]bool, len(text)+1)
	previous[0] = true
	for _, c := range pat {
		current := make([]bool, len(text)+1)
		if c == '%' {
			current[0] = previous[0]
		}
		for i, r := range text {
			switch c {
			case '%':
				current[i+1] = previous[i+1] || current[i]
			case '_':
				current[i+1] = previous[i]
			default:
				current[i+1] = previous[i] && lower(c) == lower(r)
			}
		}
		previous = current
	}
	return previous[len(text)]
}
