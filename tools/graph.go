// Code relationship resolution and traversal are adapted from agent-tools
// v2.0.0 (Apache-2.0). This Go implementation changes the Rust source.
package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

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

// Graph traverses code relationships from a canonical repo:// or symbol:// URI.
// The code graph does not yet include authored or synthesized knowledge nodes.
func Graph(ctx context.Context, gateway IndexGateway, project, directory, query string, options GraphOptions) (string, error) {
	if options.Direction == "" {
		options.Direction = "both"
	}
	if options.Direction != "in" && options.Direction != "out" && options.Direction != "both" {
		return "", fmt.Errorf("direction must be in, out, or both")
	}
	if options.Depth < 0 || options.Limit < 0 {
		return "", fmt.Errorf("graph depth and limit must be non-negative")
	}
	g, err := loadCodeGraph(ctx, gateway, project, directory, query)
	if err != nil {
		return "", err
	}
	edges, err := g.traverse(ctx, query, options.Relation, options.Direction, options.Depth, options.Limit)
	if err != nil {
		return "", err
	}
	if len(edges) == 0 {
		return fmt.Sprintf("No matching relationships from %s\n", query), nil
	}
	return renderGraphEdges(edges), nil
}

// Refs returns incoming and outgoing calls for a canonical code resource.
func Refs(ctx context.Context, gateway IndexGateway, project, directory, query string, limit int, all bool) (string, error) {
	if limit < 0 {
		return "", fmt.Errorf("graph limit must be non-negative")
	}
	g, err := loadCodeGraph(ctx, gateway, project, directory, query)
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
	return Graph(ctx, gateway, project, directory, query, GraphOptions{Relation: "imports", Direction: "both", Depth: 1, Limit: limit})
}

// Implementations returns implementation and inheritance edges.
func Implementations(ctx context.Context, gateway IndexGateway, project, directory, query string, limit int) (string, error) {
	if limit < 0 {
		return "", fmt.Errorf("graph limit must be non-negative")
	}
	g, err := loadCodeGraph(ctx, gateway, project, directory, query)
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

func loadCodeGraph(ctx context.Context, gateway IndexGateway, project, directory, query string) (*codeGraph, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !strings.HasPrefix(query, "repo://") && !strings.HasPrefix(query, "symbol://") {
		return nil, fmt.Errorf("code graph requires a canonical repo:// or symbol:// URI; knowledge and name lookup are not yet supported")
	}
	index, err := currentIndex(ctx, gateway, project, directory)
	if err != nil {
		return nil, err
	}
	g, err := buildCodeGraph(ctx, index)
	if err != nil {
		return nil, err
	}
	if _, ok := g.resources[query]; !ok {
		return nil, fmt.Errorf("Error: No graph resource found matching '%s'. Run `agent-tools index` first.\n", query)
	}
	return g, nil
}

func buildCodeGraph(ctx context.Context, index *storage.CodeIndex) (*codeGraph, error) {
	g := &codeGraph{resources: make(map[string]struct{}), outgoing: make(map[string][]int), incoming: make(map[string][]int)}
	var snapshots []relationshipSnapshot
	for _, file := range index.Files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		g.resources["repo://"+index.Repository+"/"+file.Path] = struct{}{}
		var symbols []SymbolRecord
		if err := json.Unmarshal(file.Symbols, &symbols); err != nil {
			return nil, fmt.Errorf("decode symbols for %s: %w", file.Path, err)
		}
		keys := stableSymbolKeys(symbols)
		for _, key := range keys {
			g.resources["symbol://"+index.Repository+"/"+file.Path+"#"+key] = struct{}{}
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
		source := "repo://" + index.Repository + "/" + match.SourcePath
		if rel.SourceStableKey != "" {
			source = "symbol://" + index.Repository + "/" + match.SourcePath + "#" + rel.SourceStableKey
		}
		edge := graphEdge{source: source, rawTarget: rel.Target, kind: rel.Kind, confidence: match.Confidence, file: match.SourcePath, line: rel.StartLine, ordinal: len(g.edges)}
		if match.TargetPath != "" {
			edge.target = "repo://" + index.Repository + "/" + match.TargetPath
			if match.TargetKind != "file" {
				edge.target = "symbol://" + index.Repository + "/" + match.TargetPath + "#" + match.TargetStableKey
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
