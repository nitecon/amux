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
	Type  string
	File  string
	Kind  *string
	Limit int
}

// currentIndex publishes current checkout contents and retrieves the matching
// gateway snapshot before using any stored source positions.
func currentIndex(ctx context.Context, gateway IndexGateway, project, directory string) (*storage.CodeIndex, error) {
	snapshot, err := Index(ctx, gateway, project, directory)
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

// Search searches the current checkout's stored symbol or file index.
func Search(ctx context.Context, gateway IndexGateway, project, directory, query string, options SearchOptions) (string, error) {
	kind := options.Type
	if kind == "" {
		kind = "symbol"
	}
	if kind != "symbol" && kind != "file" {
		return "", fmt.Errorf("search type %q is not supported", kind)
	}
	if options.Limit < 0 {
		return "", fmt.Errorf("search limit must be nonnegative")
	}
	index, err := currentIndex(ctx, gateway, project, directory)
	if err != nil {
		return "", err
	}
	if kind == "symbol" {
		symbols, err := findIndexedSymbols(ctx, index, query, options.File, options.Kind, options.Limit)
		if err != nil {
			return "", err
		}
		var out strings.Builder
		for _, s := range symbols {
			fmt.Fprintf(&out, "%-10s %-30s %s:%d-%d\n", s.Kind, s.Name, s.File, s.StartLine, s.EndLine)
		}
		return out.String(), nil
	}
	type match struct {
		path     string
		modified int64
	}
	var matches []match
	for _, file := range index.Files {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if !sqliteLike(file.Path, "%"+query+"%") {
			continue
		}
		matches = append(matches, match{file.Path, file.ModifiedAt})
	}
	sort.SliceStable(matches, func(i, j int) bool { return matches[i].modified > matches[j].modified })
	var out strings.Builder
	for i, m := range matches {
		if i >= options.Limit {
			break
		}
		fmt.Fprintln(&out, m.path)
	}
	return out.String(), nil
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
func SymbolLookup(ctx context.Context, gateway IndexGateway, project, directory, name string) (string, error) {
	index, err := currentIndex(ctx, gateway, project, directory)
	if err != nil {
		return "", err
	}
	var checkout projectid.Identity
	if index.Repository == "" {
		checkout, err = projectid.FromParts(directory, "")
	} else {
		checkout, err = projectid.ResolveCheckout(ctx, directory)
	}
	if err != nil {
		return "", err
	}
	if checkout.ID != index.CheckoutID || checkout.Upstream != index.Repository {
		return "", fmt.Errorf("checkout identity changed after indexing")
	}
	directory = checkout.Directory
	matches, err := findIndexedSymbols(ctx, index, name, "", nil, 10)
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
			if symbol.Name == name {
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
