package memory

import (
	"context"
	"fmt"
)

// GraphEdge is a relationship in a caller-supplied, authorized projection.
// A nil TargetID is unresolved; Reference retains the original opaque target.
// ID, Producer, and Ordinal provide the pinned traversal's ordering keys.
type GraphEdge struct {
	ID, SourceID, Reference, Relation, Producer string
	TargetID                                    *string
	Ordinal                                     *int64
	order                                       int
}

// GraphOptions bounds search-neighbor expansion. Filter applies to neighbors;
// seeds are the already selected and ranked results supplied by the caller.
type GraphOptions struct {
	Depth  int
	Limit  int
	Filter SearchFilter
}

type graphStep struct{ relation string }
type graphPath struct {
	nodes []string
	steps []graphStep
	cycle bool
}

// ExpandGraphNeighbors adds bounded graph neighbors after reranking, before
// stale penalties and scope boosts. The caller must supply an authorized
// projection of resolved and unresolved edges and authorized record metadata
// keyed by actual ID, including lifecycle-hidden transit nodes. This function
// does not load, resolve, authorize, or persist graph state. It scans every
// supplied edge, so the caller must bound the projection it supplies.
func ExpandGraphNeighbors(ctx context.Context, seeds []ScopedResult, records map[string]ScopedResult, edges []GraphEdge, options GraphOptions) ([]ScopedResult, error) {
	if options.Depth < 0 || options.Limit < 0 {
		return nil, fmt.Errorf("graph depth and limit must be nonnegative")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	result := append([]ScopedResult(nil), seeds...)
	depth := min(options.Depth, 2)
	if depth == 0 || len(seeds) == 0 {
		return result, nil
	}
	ordinal := func(e GraphEdge) int64 {
		if e.Ordinal == nil {
			return -1
		}
		return *e.Ordinal
	}
	less := func(a, b GraphEdge, reverse bool) bool {
		if a.Relation != b.Relation {
			return a.Relation < b.Relation
		}
		first, second := a.Reference, b.Reference
		if reverse {
			first, second = a.SourceID, b.SourceID
		}
		if first != second {
			return first < second
		}
		if a.Producer != b.Producer {
			return a.Producer < b.Producer
		}
		if ordinal(a) != ordinal(b) {
			return ordinal(a) < ordinal(b)
		}
		return a.ID < b.ID
	}
	// SQLite selects at most twelve sorted rows per direction. Keep only
	// those rows while scanning the supplied projection.
	insert := func(list []GraphEdge, edge GraphEdge, reverse bool) []GraphEdge {
		position := 0
		for position < len(list) && !less(edge, list[position], reverse) {
			position++
		}
		if position >= 12 {
			return list
		}
		if len(list) < 12 {
			list = append(list, GraphEdge{})
		}
		copy(list[position+1:], list[position:])
		list[position] = edge
		return list
	}
	outgoing, incoming := map[string][]GraphEdge{}, map[string][]GraphEdge{}
	for _, edge := range edges {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		outgoing[edge.SourceID] = insert(outgoing[edge.SourceID], edge, false)
		if edge.TargetID != nil {
			incoming[*edge.TargetID] = insert(incoming[*edge.TargetID], edge, true)
		}
	}
	seedLimit := min(len(seeds), max(options.Limit, 1))
	queue := make([]graphPath, 0, seedLimit)
	seedScores := make(map[string]float32, seedLimit)
	for _, s := range seeds[:seedLimit] {
		queue = append(queue, graphPath{nodes: []string{s.ID}})
		seedScores[s.ID] = s.Score
	}
	pathLimit := 300
	if options.Limit < 100 {
		pathLimit = max(options.Limit*3, 1)
	}
	paths := make([]graphPath, 0, pathLimit)
traversal:
	for head := 0; head < len(queue); head++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		path := queue[head]
		if len(path.steps) >= depth {
			continue
		}
		node := path.nodes[len(path.nodes)-1]
		count := 0
		process := func(edge GraphEdge, reverse bool) bool {
			count++
			var neighbor string
			if reverse {
				neighbor = edge.SourceID
			} else if edge.TargetID != nil {
				neighbor = *edge.TargetID
			} else {
				return false
			}
			cycle := false
			for _, id := range path.nodes {
				if id == neighbor {
					cycle = true
					break
				}
			}
			next := graphPath{nodes: append(append([]string(nil), path.nodes...), neighbor), steps: append(append([]graphStep(nil), path.steps...), graphStep{relation: edge.Relation}), cycle: cycle}
			paths = append(paths, next)
			if len(paths) >= pathLimit {
				return true
			}
			if !cycle {
				queue = append(queue, next)
			}
			return false
		}
		for _, edge := range outgoing[node] {
			if count == 12 {
				break
			}
			if process(edge, false) {
				break traversal
			}
		}
		for _, edge := range incoming[node] {
			if count == 12 {
				break
			}
			if process(edge, true) {
				break traversal
			}
		}
	}
	known := make(map[string]bool, len(result))
	for _, r := range result {
		known[r.ID] = true
	}
	budget := options.Limit / 3
	if options.Limit%3 != 0 {
		budget++
	}
	budget = max(budget, 1)
	added := 0
	for _, path := range paths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if added >= budget {
			break
		}
		neighbor := path.nodes[len(path.nodes)-1]
		if path.cycle || known[neighbor] {
			continue
		}
		item, ok := records[neighbor]
		if !ok || !visibleSearchResult(item, options.Filter) {
			continue
		}
		step := path.steps[len(path.steps)-1]
		factor := float32(0.60)
		switch step.relation {
		case "supports":
			factor = 0.80
		case "supersedes":
			factor = 0.78
		case "derived_from":
			factor = 0.70
		case "links_to":
			factor = 0.65
		case "cites":
			factor = 0.62
		}
		score := seedScores[path.nodes[0]] * factor
		if len(path.steps) == 2 {
			score *= 0.75
		}
		item.RankedResult = RankedResult{ID: neighbor, Score: score}
		item.GraphRelation = step.relation
		item.GraphDistance = len(path.steps)
		known[neighbor] = true
		result = append(result, item)
		added++
	}
	return result, nil
}
