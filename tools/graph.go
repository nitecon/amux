// Code relationship resolution and traversal are adapted from agent-tools
// v2.0.0 (Apache-2.0). This Go implementation changes the Rust source.
package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
)

// GraphOptions selects relationships in a code graph. Callers supply the
// desired depth and limit; zero means no edges, matching the reference.
type GraphOptions struct {
	Relation, Direction string
	Depth, Limit        int
}

type graphEdge struct {
	source, target, rawTarget, kind, confidence, file string
	line, ordinal                                     int
	resolveReference                                  bool
}
type codeGraph struct {
	resources map[string]struct{}
	edges     []graphEdge
	outgoing  map[string][]int
	incoming  map[string][]int
}
type traversedEdge struct {
	edge      graphEdge
	depth     int
	direction string
}

// Graph traverses current knowledge and code relationships in this checkout.
func Graph(ctx context.Context, gateway IndexGateway, project, directory, query string, options GraphOptions) (string, error) {
	return (CheckoutTools{}).Graph(ctx, gateway, project, directory, query, options)
}

func (ops CheckoutTools) Graph(ctx context.Context, gateway IndexGateway, project, directory, query string, options GraphOptions) (string, error) {
	if options.Direction == "" {
		options.Direction = "both"
	}
	if options.Direction != "in" && options.Direction != "out" && options.Direction != "both" {
		return "", fmt.Errorf("direction must be in, out, or both")
	}
	if options.Depth < 0 || options.Limit < 0 {
		return "", fmt.Errorf("graph depth and limit must be non-negative")
	}
	g, query, err := ops.loadKnowledgeGraph(ctx, gateway, project, directory, query)
	if err != nil {
		return "", err
	}
	edges, err := g.traverse(ctx, query, options.Relation, options.Direction, options.Depth, options.Limit)
	if err != nil {
		return "", err
	}
	if access, ok := gateway.(KnowledgeAccessGateway); ok {
		recordKnowledgeAccess(ctx, access, project, []string{query})
	}
	if len(edges) == 0 {
		return fmt.Sprintf("No matching relationships from %s\n", query), nil
	}
	return renderGraphEdges(edges), nil
}

// Refs returns incoming and outgoing calls for a current resource.
func Refs(ctx context.Context, gateway IndexGateway, project, directory, query string, limit int, all bool) (string, error) {
	return (CheckoutTools{}).Refs(ctx, gateway, project, directory, query, limit, all)
}

func (ops CheckoutTools) Refs(ctx context.Context, gateway IndexGateway, project, directory, query string, limit int, all bool) (string, error) {
	if limit < 0 {
		return "", fmt.Errorf("graph limit must be non-negative")
	}
	g, query, err := ops.loadKnowledgeGraph(ctx, gateway, project, directory, query)
	if err != nil {
		return "", err
	}
	fetch := limit
	if !all {
		if limit > int(^uint(0)>>1)/5 {
			fetch = int(^uint(0) >> 1)
		} else {
			fetch = limit * 5
		}
	}
	edges, err := g.traverse(ctx, query, "calls", "both", 1, fetch)
	if err != nil {
		return "", err
	}
	if access, ok := gateway.(KnowledgeAccessGateway); ok {
		recordKnowledgeAccess(ctx, access, project, []string{query})
	}
	hidden := 0
	if !all {
		kept := edges[:0]
		for _, edge := range edges {
			if edge.edge.target == "" {
				hidden++
			} else {
				kept = append(kept, edge)
			}
		}
		edges = kept
	}
	if len(edges) > limit {
		edges = edges[:limit]
	}
	out := ""
	if len(edges) == 0 {
		out = fmt.Sprintf("No resolved call relationships from %s\n", query)
	} else {
		out = renderGraphEdges(edges)
	}
	if hidden > 0 {
		out += fmt.Sprintf("(%d unresolved references hidden; pass --all to include them)\n", hidden)
	}
	return out, nil
}

// Imports returns incoming and outgoing import edges for a code resource.
func Imports(ctx context.Context, gateway IndexGateway, project, directory, query string, limit int) (string, error) {
	return (CheckoutTools{}).Imports(ctx, gateway, project, directory, query, limit)
}

func (ops CheckoutTools) Imports(ctx context.Context, gateway IndexGateway, project, directory, query string, limit int) (string, error) {
	return ops.Graph(ctx, gateway, project, directory, query, GraphOptions{Relation: "imports", Direction: "both", Depth: 1, Limit: limit})
}

// Implementations returns implementation and inheritance edges.
func Implementations(ctx context.Context, gateway IndexGateway, project, directory, query string, limit int) (string, error) {
	return (CheckoutTools{}).Implementations(ctx, gateway, project, directory, query, limit)
}

func (ops CheckoutTools) Implementations(ctx context.Context, gateway IndexGateway, project, directory, query string, limit int) (string, error) {
	if limit < 0 {
		return "", fmt.Errorf("graph limit must be non-negative")
	}
	g, query, err := ops.loadKnowledgeGraph(ctx, gateway, project, directory, query)
	if err != nil {
		return "", err
	}
	edges, err := g.traverse(ctx, query, "implements", "both", 1, limit)
	if err != nil {
		return "", err
	}
	if len(edges) < limit {
		more, err := g.traverse(ctx, query, "inherits", "both", 1, limit-len(edges))
		if err != nil {
			return "", err
		}
		edges = append(edges, more...)
	}
	sort.SliceStable(edges, func(i, j int) bool {
		a, b := edges[i].edge, edges[j].edge
		if a.kind != b.kind {
			return a.kind < b.kind
		}
		if a.source != b.source {
			return a.source < b.source
		}
		return a.target < b.target
	})
	if len(edges) == 0 {
		return fmt.Sprintf("No inheritance or implementation relationships from %s\n", query), nil
	}
	return renderGraphEdges(edges), nil
}

func (ops CheckoutTools) loadKnowledgeGraph(ctx context.Context, gateway IndexGateway, project, directory, query string) (*codeGraph, string, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	snapshot, err := ops.LoadKnowledgeSnapshot(ctx, gateway, project, directory, nil)
	if err != nil {
		return nil, "", err
	}
	resource, err := snapshot.Resolve(query)
	if err != nil {
		return nil, "", err
	}
	if resource == nil {
		return nil, "", fmt.Errorf("knowledge resource %q was not found in the selected checkout", query)
	}
	return snapshot.graph, resource.URI, nil
}

func (ops CheckoutTools) indexedCheckout(ctx context.Context, index *storage.CodeIndex, directory string) (projectid.Identity, error) {
	var checkout projectid.Identity
	var err error
	if index.Repository == "" {
		checkout, err = projectid.FromParts(directory, "")
	} else {
		checkout, err = ops.git().Resolve(ctx, directory)
	}
	if err != nil {
		return checkout, err
	}
	if checkout.ID != index.CheckoutID || checkout.Upstream != index.Repository {
		return checkout, fmt.Errorf("checkout repository changed after indexing")
	}
	return checkout, nil
}

// In explicit local mode only, an unsuccessful Git origin command uses the
// canonical selected directory as the public namespace, as the pinned tool
// does. This display identity does not affect the index's local binding.
func graphPublicNamespace(ctx context.Context, directory string, local bool) (string, error) {
	return (CheckoutTools{}).graphPublicNamespace(ctx, directory, local)
}

func (ops CheckoutTools) graphPublicNamespace(ctx context.Context, directory string, local bool) (string, error) {
	origin, err := ops.git().Observe(ctx, directory, "remote", "get-url", "origin")
	if err != nil {
		if !local || projectid.IsGitContextError(err) || errors.Is(err, projectid.ErrGitOutputLimit) {
			return "", fmt.Errorf("observe checkout origin: %w", err)
		}
		return localGraphNamespace(directory)
	}
	origin = strings.TrimSpace(origin)
	if local && origin == "" {
		return localGraphNamespace(directory)
	}
	return graphPublicRepository(origin)
}

// Rust's Windows canonical paths use verbatim prefixes, while checkout IDs
// deliberately use the ordinary drive or UNC spelling.
func localGraphNamespace(directory string) (string, error) {
	if runtime.GOOS != "windows" {
		return directory, nil
	}
	if strings.HasPrefix(directory, `\\?\`) || strings.HasPrefix(directory, `\\.\`) {
		return "", fmt.Errorf("local checkout path cannot be represented as a graph namespace")
	}
	if strings.HasPrefix(directory, `\\`) {
		return `\\?\UNC\` + strings.TrimPrefix(directory, `\\`), nil
	}
	volume := filepath.VolumeName(directory)
	if len(volume) == 2 && volume[1] == ':' && filepath.IsAbs(directory) {
		return `\\?\` + directory, nil
	}
	return "", fmt.Errorf("local checkout path cannot be represented as a graph namespace")
}

// graphPublicRepository reproduces the pinned URI spelling independently of
// the authenticated canonical binding, while removing URL credentials and
// query/fragment data before they can enter a public resource identifier.
func graphPublicRepository(origin string) (string, error) {
	invalid := func() (string, error) { return "", fmt.Errorf("checkout origin cannot be represented safely") }
	if marker := strings.Index(origin, "://"); marker >= 0 {
		parsed, err := url.Parse(origin)
		if err != nil || parsed.Host == "" {
			return invalid()
		}
		switch strings.ToLower(parsed.Scheme) {
		case "http", "https", "ssh", "git":
		default:
			return invalid()
		}
		authorityStart := marker + 3
		authorityEnd := len(origin)
		if end := strings.IndexAny(origin[authorityStart:], "/?#"); end >= 0 {
			authorityEnd = authorityStart + end
		}
		authority := origin[authorityStart:authorityEnd]
		if at := strings.LastIndexByte(authority, '@'); at >= 0 {
			authority = authority[at+1:]
		}
		origin = origin[:authorityStart] + authority + origin[authorityEnd:]
		var safe bool
		origin, safe = projectid.SanitizeCloneOriginURL(origin)
		if !safe {
			return invalid()
		}
	} else {
		if end := strings.IndexAny(origin, "?#"); end >= 0 {
			origin = origin[:end]
		}
		colon := strings.IndexByte(origin, ':')
		if at := strings.IndexByte(origin, '@'); at >= 0 && colon > at {
			origin = origin[at+1:]
		}
	}
	if _, err := projectid.CanonicalRemote(origin); err != nil {
		return invalid()
	}
	for _, scheme := range []string{"https://", "http://", "ssh://"} {
		if rest, found := strings.CutPrefix(origin, scheme); found {
			origin = rest
			break
		}
	}
	if colon := strings.IndexByte(origin, ':'); colon >= 0 {
		slash := strings.IndexByte(origin, '/')
		if slash < 0 || colon < slash {
			origin = origin[:colon] + "/" + origin[colon+1:]
		}
	}
	return origin, nil
}

func buildCodeGraph(ctx context.Context, index *storage.CodeIndex, publicRepository string) (*codeGraph, error) {
	g := &codeGraph{resources: make(map[string]struct{}), outgoing: make(map[string][]int), incoming: make(map[string][]int)}
	var snapshots []relationshipSnapshot
	for _, file := range index.Files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		g.resources["repo://"+publicRepository+"/"+file.Path] = struct{}{}
		var symbols []SymbolRecord
		if err := json.Unmarshal(file.Symbols, &symbols); err != nil {
			return nil, fmt.Errorf("decode symbols for %s: %w", file.Path, err)
		}
		keys := stableSymbolKeys(symbols)
		for _, key := range keys {
			g.resources["symbol://"+publicRepository+"/"+file.Path+"#"+key] = struct{}{}
		}
		var rels []relationship
		if err := json.Unmarshal(file.Relationships, &rels); err != nil {
			return nil, fmt.Errorf("decode relationships for %s: %w", file.Path, err)
		}
		snapshots = append(snapshots, relationshipSnapshot{Path: file.Path, Language: file.Language, Symbols: symbols, Relationships: rels})
	}
	resolved, err := resolveRelationships(ctx, snapshots)
	if err != nil {
		return nil, err
	}
	for _, match := range resolved {
		rel := match.Relationship
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		source := "repo://" + publicRepository + "/" + match.SourcePath
		if rel.SourceStableKey != "" {
			source = "symbol://" + publicRepository + "/" + match.SourcePath + "#" + rel.SourceStableKey
		}
		edge := graphEdge{source: source, rawTarget: rel.Target, kind: rel.Kind, confidence: match.Confidence, file: match.SourcePath, line: rel.StartLine, ordinal: len(g.edges)}
		if match.TargetPath != "" {
			edge.target = "repo://" + publicRepository + "/" + match.TargetPath
			if match.TargetKind != "file" {
				edge.target = "symbol://" + publicRepository + "/" + match.TargetPath + "#" + match.TargetStableKey
			}
		}
		g.edges = append(g.edges, edge)
		g.outgoing[edge.source] = append(g.outgoing[edge.source], edge.ordinal)
		if edge.target != "" {
			g.incoming[edge.target] = append(g.incoming[edge.target], edge.ordinal)
		}
	}
	return g, nil
}

func (g *codeGraph) traverse(ctx context.Context, start, relation, direction string, depth, limit int) ([]traversedEdge, error) {
	if depth == 0 || limit == 0 {
		return nil, nil
	}
	type queued struct {
		uri   string
		depth int
	}
	queue := []queued{{start, 0}}
	visitedNodes := map[string]bool{start: true}
	visitedEdges := map[int]bool{}
	var result []traversedEdge
	for len(queue) > 0 && len(result) < limit {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		current := queue[0]
		queue = queue[1:]
		if current.depth >= depth {
			continue
		}
		var indexes []int
		if direction == "out" || direction == "both" {
			indexes = append(indexes, g.outgoing[current.uri]...)
		}
		if direction == "in" || direction == "both" {
			indexes = append(indexes, g.incoming[current.uri]...)
		}
		var adjacent []graphEdge
		for _, index := range indexes {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			edge := g.edges[index]
			if relation != "" && edge.kind != relation {
				continue
			}
			adjacent = append(adjacent, edge)
		}
		sort.SliceStable(adjacent, func(i, j int) bool {
			a, b := adjacent[i], adjacent[j]
			if a.kind != b.kind {
				return a.kind < b.kind
			}
			if a.source != b.source {
				return a.source < b.source
			}
			at, bt := a.target, b.target
			if at == "" {
				at = a.rawTarget
			}
			if bt == "" {
				bt = b.rawTarget
			}
			if at != bt {
				return at < bt
			}
			return a.ordinal < b.ordinal
		})
		for _, edge := range adjacent {
			if len(result) >= limit {
				break
			}
			if visitedEdges[edge.ordinal] {
				continue
			}
			visitedEdges[edge.ordinal] = true
			dir, next := "in", edge.source
			if edge.source == current.uri {
				dir, next = "out", edge.target
			}
			result = append(result, traversedEdge{edge: edge, depth: current.depth + 1, direction: dir})
			if next != "" && !visitedNodes[next] {
				visitedNodes[next] = true
				queue = append(queue, queued{next, current.depth + 1})
			}
		}
	}
	return result, nil
}

func renderGraphEdges(edges []traversedEdge) string {
	var out strings.Builder
	for _, item := range edges {
		edge := item.edge
		target := edge.target
		prefix := ""
		if target == "" {
			target = edge.rawTarget
			prefix = "?"
		}
		if target == "" {
			target = "?"
		}
		location := ""
		if edge.file != "" {
			location = " " + edge.file
			if edge.line > 0 {
				location += fmt.Sprintf(":%d", edge.line)
			}
		}
		fmt.Fprintf(&out, "d%d %s %s %s -> %s%s [%s]%s\n", item.depth, item.direction, edge.kind, edge.source, prefix, target, edge.confidence, location)
	}
	return out.String()
}
