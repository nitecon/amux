// Current relationship traversal follows agent-memory v1.13.11 (Apache-2.0).
package memory

import (
	"context"
	"encoding/json"
	"errors"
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
	type source struct {
		id       string
		raw      json.RawMessage
		verified bool
	}
	sources := make([]source, 0, len(b.records))
	mapped := map[string]string{}
	for _, r := range b.records {
		mapped[r.ID] = r.ID
	}
	for _, r := range b.records {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		var provenance map[string]json.RawMessage
		_ = json.Unmarshal(gatewayMemoryProvenance(r.Provenance), &provenance)
		state, snapshot, handled, err := currentSnapshotFromProvenance(r, b.project, provenance)
		if err != nil {
			return "", err
		}
		if handled {
			if previous, exists := mapped[state.SourceID]; exists && previous != r.ID {
				return "", fmt.Errorf("duplicate current source memory identity %q", state.SourceID)
			}
			mapped[state.SourceID] = r.ID
			sources = append(sources, source{r.ID, snapshot.Fields["relationships"], true})
			continue
		}
		doc, err := currentRecordOKFDocument(r)
		if errors.Is(err, ErrRecordNoOKF) {
			continue
		}
		if err != nil {
			return "", err
		}
		concept, err := semanticParseConcept(doc)
		if err != nil {
			return "", err
		}
		ext, _ := concept.fields["x-agent-memory"].(map[string]any)
		raw, err := json.Marshal(ext["edges"])
		if err != nil {
			return "", err
		}
		sources = append(sources, source{r.ID, raw, false})
	}
	var edges []okfGraphEdge
	for _, source := range sources {
		var items []struct {
			Destination    *string `json:"dst_memory_id"`
			Ref            string  `json:"dst_ref"`
			Target         string  `json:"target"`
			Relation       string  `json:"relation"`
			Producer       string  `json:"producer"`
			SourceProducer string  `json:"x-agent-memory-producer"`
			Ordinal        *int64  `json:"ordinal"`
		}
		if err := json.Unmarshal(source.raw, &items); err != nil {
			return "", fmt.Errorf("invalid current relationships: %w", err)
		}
		for i, item := range items {
			if item.Producer == "" {
				item.Producer = item.SourceProducer
			}
			e := okfGraphEdge{src: source.id, ref: item.Ref, relation: item.Relation, producer: item.Producer, ordinal: -1, order: i}
			if e.ref == "" {
				e.ref = item.Target
			}
			if item.Ordinal != nil {
				e.ordinal = *item.Ordinal
			}
			if source.verified && item.Destination != nil {
				e.dst = mapped[*item.Destination]
			}
			edges = append(edges, e)
		}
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
