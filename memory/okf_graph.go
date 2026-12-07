// Current relationship traversal follows agent-memory v1.13.11 (Apache-2.0).
package memory

import (
	"context"
	"fmt"
	"sort"
	"strings"
)

// OKFGraphOptions selects a bounded traversal of current relationships.
type OKFGraphOptions struct {
	Direction string
	Relation  *string
	Depth     int
	Limit     int
}
type okfGraphEdge struct {
	src, dst, ref, relation, producer string
	ordinal                           int64
	order                             int
}

// Graph traverses only explicitly resolved relationships in this current scope.
func (b *OKFCurrentBundle) Graph(ctx context.Context, target string, options OKFGraphOptions) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	root, err := b.resolve(target)
	if err != nil {
		return "", err
	}
	if options.Direction != "outgoing" && options.Direction != "incoming" && options.Direction != "both" {
		return "", fmt.Errorf("invalid graph direction %q", options.Direction)
	}
	if options.Depth < 0 || options.Limit < 0 {
		return "", fmt.Errorf("graph depth and limit must be nonnegative")
	}
	if options.Depth > 8 {
		options.Depth = 8
	}
	if options.Limit < 1 {
		options.Limit = 1
	}
	if options.Limit > 1000 {
		options.Limit = 1000
	}
	projected, err := projectCurrentGraphEdges(ctx, b.records)
	if err != nil {
		return "", err
	}
	edges := make([]okfGraphEdge, 0, len(projected))
	for _, edge := range projected {
		ordinal := int64(-1)
		if edge.Ordinal != nil {
			ordinal = *edge.Ordinal
		}
		destination := ""
		if edge.TargetID != nil {
			destination = *edge.TargetID
		}
		edges = append(edges, okfGraphEdge{src: edge.SourceID, dst: destination, ref: edge.Reference, relation: edge.Relation, producer: edge.Producer, ordinal: ordinal, order: edge.order})
	}
	type path struct{ nodes []string }
	queue := []path{{[]string{root.ID}}}
	var paths []string
	type diagnostic struct{ source, ref, relation string }
	var diagnostics []diagnostic
	quote := func(s string) string { return strings.ReplaceAll(s, `"`, `&quot;`) }
	render := func() string {
		var out strings.Builder
		for _, path := range paths {
			out.WriteString(path)
		}
		for _, d := range diagnostics {
			fmt.Fprintf(&out, "<result status=\"okf_graph_unresolved\" source=\"%s\" reference=\"%s\" relation=\"%s\"/>\n", quote(d.source), quote(d.ref), quote(d.relation))
		}
		return out.String()
	}
	for len(queue) > 0 {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		current := queue[0]
		queue = queue[1:]
		if len(current.nodes)-1 >= options.Depth {
			continue
		}
		node := current.nodes[len(current.nodes)-1]
		type adjacent struct {
			edge     okfGraphEdge
			reversed bool
		}
		var outgoing, incoming []adjacent
		for _, e := range edges {
			if e.src == node && options.Direction != "incoming" {
				outgoing = append(outgoing, adjacent{e, false})
			}
			if e.dst == node && options.Direction != "outgoing" {
				incoming = append(incoming, adjacent{e, true})
			}
		}
		less := func(a, b okfGraphEdge, reverse bool) bool {
			if a.relation != b.relation {
				return a.relation < b.relation
			}
			x, y := a.ref, b.ref
			if reverse {
				x, y = a.src, b.src
			}
			if x != y {
				return x < y
			}
			if a.producer != b.producer {
				return a.producer < b.producer
			}
			if a.ordinal != b.ordinal {
				return a.ordinal < b.ordinal
			}
			return a.order < b.order
		}
		sort.SliceStable(outgoing, func(i, j int) bool { return less(outgoing[i].edge, outgoing[j].edge, false) })
		sort.SliceStable(incoming, func(i, j int) bool { return less(incoming[i].edge, incoming[j].edge, true) })
		adjacentEdges := append(outgoing, incoming...)
		if len(adjacentEdges) > 25 {
			adjacentEdges = adjacentEdges[:25]
		}
		for _, a := range adjacentEdges {
			e := a.edge
			if options.Relation != nil && e.relation != *options.Relation {
				continue
			}
			next := e.dst
			if a.reversed {
				next = e.src
			}
			if next == "" {
				diagnostics = append(diagnostics, diagnostic{node, e.ref, e.relation})
				continue
			}
			cycle := false
			for _, id := range current.nodes {
				if id == next {
					cycle = true
					break
				}
			}
			nodes := append(append([]string{}, current.nodes...), next)
			paths = append(paths, fmt.Sprintf("<result status=\"okf_graph_path\" root=\"%s\" path=\"%s\" depth=\"%d\" cycle=\"%t\"/>\n", quote(root.ID), quote(strings.Join(nodes, " -> ")), len(nodes)-1, cycle))
			if len(paths) >= options.Limit {
				return render(), nil
			}
			if !cycle {
				queue = append(queue, path{nodes})
			}
		}
	}
	sort.Slice(diagnostics, func(i, j int) bool {
		a, b := diagnostics[i], diagnostics[j]
		if a.source != b.source {
			return a.source < b.source
		}
		if a.relation != b.relation {
			return a.relation < b.relation
		}
		return a.ref < b.ref
	})
	unique := diagnostics[:0]
	for _, s := range diagnostics {
		if len(unique) == 0 || unique[len(unique)-1] != s {
			unique = append(unique, s)
		}
	}
	diagnostics = unique
	return render(), nil
}
