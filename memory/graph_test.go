package memory

import (
	"context"
	"errors"
	"fmt"
	"math"
	"reflect"
	"testing"
)

func graphString(s string) *string { return &s }
func graphOrdinal(i int64) *int64  { return &i }
func graphRecord(id, project string) ScopedResult {
	return ScopedResult{RankedResult: RankedResult{ID: id}, ProjectIdent: project, ConceptType: "decision", Tags: []string{"keep"}}
}
func graphIDs(results []ScopedResult) []string {
	ids := make([]string, len(results))
	for i, r := range results {
		ids[i] = r.ID
	}
	return ids
}

func TestExpandGraphNeighborsBreadthFirstDirectionAndScores(t *testing.T) {
	seeds := []ScopedResult{{RankedResult: RankedResult{ID: "a", Score: 0.9}, ProjectIdent: "p"}}
	records := map[string]ScopedResult{"b": graphRecord("b", "p"), "c": graphRecord("c", "p"), "d": graphRecord("d", "p")}
	edges := []GraphEdge{
		{ID: "3", SourceID: "d", TargetID: graphString("a"), Reference: "a", Relation: "derived_from"},
		{ID: "2", SourceID: "b", TargetID: graphString("c"), Reference: "c", Relation: "cites"},
		{ID: "1", SourceID: "a", TargetID: graphString("b"), Reference: "b", Relation: "supports"},
	}
	got, err := ExpandGraphNeighbors(t.Context(), seeds, records, edges, GraphOptions{Depth: 9, Limit: 9})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"a", "b", "d", "c"}; !reflect.DeepEqual(graphIDs(got), want) {
		t.Fatalf("ids=%v want=%v", graphIDs(got), want)
	}
	for i, want := range []struct {
		score    float32
		relation string
		distance int
	}{{0.72, "supports", 1}, {0.63, "derived_from", 1}, {0.9 * 0.62 * 0.75, "cites", 2}} {
		r := got[i+1]
		if math.Abs(float64(r.Score-want.score)) > 1e-6 || r.GraphRelation != want.relation || r.GraphDistance != want.distance || r.BM25Rank != nil || r.VectorRank != nil {
			t.Fatalf("neighbor %d=%+v", i, r)
		}
	}
	if len(seeds) != 1 || seeds[0].Score != 0.9 {
		t.Fatal("input seed mutated")
	}
}

func TestExpandGraphNeighborsHiddenTransitAndNoDoubleBoost(t *testing.T) {
	seeds := []ScopedResult{{RankedResult: RankedResult{ID: "a", Score: 1}, ProjectIdent: "p"}}
	hidden := graphRecord("b", "p")
	hidden.Deprecated = true
	stale := graphRecord("c", "p")
	stale.Stale = true
	edges := []GraphEdge{{ID: "1", SourceID: "a", TargetID: graphString("b"), Reference: "b", Relation: "links_to"}, {ID: "2", SourceID: "b", TargetID: graphString("c"), Reference: "c", Relation: "supports"}}
	got, err := ExpandGraphNeighbors(t.Context(), seeds, map[string]ScopedResult{"b": hidden, "c": stale}, edges, GraphOptions{Depth: 2, Limit: 3, Filter: SearchFilter{OnlyProject: "p", ConceptType: "decision", Tag: "keep"}})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"a", "c"}; !reflect.DeepEqual(graphIDs(got), want) {
		t.Fatalf("ids=%v", graphIDs(got))
	}
	if math.Abs(float64(got[1].Score-0.6)) > 1e-6 {
		t.Fatalf("unadjusted neighbor score=%v", got[1].Score)
	}
	adjusted := ApplyVisibilityAndBoosts(got, SearchFilter{}, DefaultScopeBoosts("p"))
	if math.Abs(float64(adjusted[1].Score-0.81)) > 1e-6 {
		t.Fatalf("stale/project applied incorrectly: %+v", adjusted)
	}
}

func TestExpandGraphNeighborsFanoutCyclesAndBounds(t *testing.T) {
	seed := []ScopedResult{{RankedResult: RankedResult{ID: "a", Score: 1}}}
	edges := []GraphEdge{}
	for i := 0; i < 12; i++ {
		edges = append(edges, GraphEdge{ID: fmt.Sprint(i), SourceID: "a", Reference: fmt.Sprintf("external-%02d", i), Relation: "cites"})
	}
	edges = append(edges, GraphEdge{ID: "incoming", SourceID: "b", TargetID: graphString("a"), Reference: "a", Relation: "supports"})
	got, err := ExpandGraphNeighbors(t.Context(), seed, map[string]ScopedResult{"b": graphRecord("b", "p")}, edges, GraphOptions{Depth: 2, Limit: 30})
	if err != nil || len(got) != 1 {
		t.Fatalf("unresolved edges must consume outgoing fanout: %+v err=%v", got, err)
	}
	// A cycle occupies the sole path slot when limit=0; it is not a neighbor.
	edges = []GraphEdge{{ID: "1", SourceID: "a", TargetID: graphString("a"), Reference: "a", Relation: "cites"}, {ID: "2", SourceID: "a", TargetID: graphString("b"), Reference: "b", Relation: "supports"}}
	got, err = ExpandGraphNeighbors(t.Context(), seed, map[string]ScopedResult{"b": graphRecord("b", "p")}, edges, GraphOptions{Depth: 2, Limit: 0})
	if err != nil || len(got) != 1 {
		t.Fatalf("zero-limit path cap: %+v err=%v", got, err)
	}
	for _, limit := range []int{0, 1, 2, 3} {
		edges = []GraphEdge{{ID: "1", SourceID: "a", TargetID: graphString("b"), Reference: "b", Relation: "supports"}, {ID: "2", SourceID: "a", TargetID: graphString("c"), Reference: "c", Relation: "supports"}}
		got, err = ExpandGraphNeighbors(t.Context(), seed, map[string]ScopedResult{"b": graphRecord("b", "p"), "c": graphRecord("c", "p")}, edges, GraphOptions{Depth: 1, Limit: limit})
		if err != nil || len(got) != 2 {
			t.Fatalf("limit %d budget got=%v err=%v", limit, graphIDs(got), err)
		}
	}
	if _, err = ExpandGraphNeighbors(t.Context(), seed, nil, nil, GraphOptions{Depth: -1}); err == nil {
		t.Fatal("negative depth accepted")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err = ExpandGraphNeighbors(ctx, seed, nil, nil, GraphOptions{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel err=%v", err)
	}
}

func TestExpandGraphNeighborsFirstPathAndOrdering(t *testing.T) {
	seeds := []ScopedResult{{RankedResult: RankedResult{ID: "a", Score: 1}}, {RankedResult: RankedResult{ID: "z", Score: 0.5}}}
	records := map[string]ScopedResult{"b": graphRecord("b", "p"), "c": graphRecord("c", "p")}
	edges := []GraphEdge{
		{ID: "z", SourceID: "a", TargetID: graphString("c"), Reference: "c", Relation: "supports", Producer: "p", Ordinal: graphOrdinal(1)},
		{ID: "a", SourceID: "a", TargetID: graphString("b"), Reference: "b", Relation: "supports", Producer: "p", Ordinal: graphOrdinal(1)},
		{ID: "2", SourceID: "z", TargetID: graphString("b"), Reference: "b", Relation: "cites"},
	}
	got, err := ExpandGraphNeighbors(t.Context(), seeds, records, edges, GraphOptions{Depth: 2, Limit: 6})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"a", "z", "b", "c"}; !reflect.DeepEqual(graphIDs(got), want) {
		t.Fatalf("ids=%v", graphIDs(got))
	}
	if got[2].Score != 0.8 || got[2].GraphRelation != "supports" {
		t.Fatalf("first path not retained: %+v", got[2])
	}
}

func TestExpandGraphNeighborsTieKeysAndKnownSeedTransit(t *testing.T) {
	seeds := []ScopedResult{{RankedResult: RankedResult{ID: "a", Score: 1}}, {RankedResult: RankedResult{ID: "b", Score: 0.5}}}
	records := map[string]ScopedResult{"x": graphRecord("x", "p"), "y": graphRecord("y", "p"), "z": graphRecord("z", "p"), "w": graphRecord("w", "p")}
	edges := []GraphEdge{
		{ID: "d", SourceID: "a", TargetID: graphString("z"), Reference: "same", Relation: "supports", Producer: "b"},
		{ID: "c", SourceID: "a", TargetID: graphString("y"), Reference: "same", Relation: "supports", Producer: "a", Ordinal: graphOrdinal(0)},
		{ID: "b", SourceID: "a", TargetID: graphString("x"), Reference: "same", Relation: "supports", Producer: "a"},
		{ID: "a", SourceID: "b", TargetID: graphString("w"), Reference: "w", Relation: "supports"},
		{ID: "e", SourceID: "a", TargetID: graphString("b"), Reference: "same", Relation: "supports", Producer: "z"},
	}
	got, err := ExpandGraphNeighbors(t.Context(), seeds, records, edges, GraphOptions{Depth: 2, Limit: 12})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"a", "b", "x", "y", "z", "w"}; !reflect.DeepEqual(graphIDs(got), want) {
		t.Fatalf("ids=%v want=%v", graphIDs(got), want)
	}
	// b is a root in the BFS queue, so its direct path wins before the path
	// through a's already-known b node is expanded.
	if got[5].GraphDistance != 1 || got[5].Score != 0.4 {
		t.Fatalf("known seed path: %+v", got[5])
	}
}

func TestExpandGraphNeighborsKeepsTopTwelveAndIncomingRemainder(t *testing.T) {
	seed := []ScopedResult{{RankedResult: RankedResult{ID: "a", Score: 1}}}
	records := map[string]ScopedResult{"x": graphRecord("x", "p"), "y": graphRecord("y", "p"), "b": graphRecord("b", "p"), "c": graphRecord("c", "p")}
	unresolved := func() []GraphEdge {
		var out []GraphEdge
		for i := 9; i >= 0; i-- {
			out = append(out, GraphEdge{ID: fmt.Sprintf("u%02d", i), SourceID: "a", Reference: fmt.Sprintf("r%02d", i), Relation: "cites"})
		}
		return out
	}
	incoming := []GraphEdge{{ID: "incoming-c", SourceID: "c", TargetID: graphString("a"), Reference: "a", Relation: "supports"}, {ID: "incoming-b", SourceID: "b", TargetID: graphString("a"), Reference: "a", Relation: "supports"}}
	t.Run("eleven outgoing permits one incoming", func(t *testing.T) {
		edges := append(unresolved(), GraphEdge{ID: "resolved", SourceID: "a", TargetID: graphString("x"), Reference: "z", Relation: "supports"})
		edges = append(edges, incoming...)
		got, err := ExpandGraphNeighbors(t.Context(), seed, records, edges, GraphOptions{Depth: 1, Limit: 30})
		if err != nil {
			t.Fatal(err)
		}
		if want := []string{"a", "x", "b"}; !reflect.DeepEqual(graphIDs(got), want) {
			t.Fatalf("ids=%v want=%v", graphIDs(got), want)
		}
	})
	t.Run("top twelve displace later edges and starve incoming", func(t *testing.T) {
		edges := []GraphEdge{{ID: "late", SourceID: "a", TargetID: graphString("c"), Reference: "r11", Relation: "cites"}, {ID: "ordinal-zero", SourceID: "a", TargetID: graphString("y"), Reference: "r10", Relation: "cites", Ordinal: graphOrdinal(0)}, {ID: "ordinal-null", SourceID: "a", TargetID: graphString("x"), Reference: "r10", Relation: "cites"}}
		edges = append(edges, unresolved()...)
		edges = append(edges, incoming...)
		got, err := ExpandGraphNeighbors(t.Context(), seed, records, edges, GraphOptions{Depth: 1, Limit: 30})
		if err != nil {
			t.Fatal(err)
		}
		if want := []string{"a", "x", "y"}; !reflect.DeepEqual(graphIDs(got), want) {
			t.Fatalf("ids=%v want=%v", graphIDs(got), want)
		}
	})
}
