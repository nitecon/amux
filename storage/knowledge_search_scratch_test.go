package storage

import (
	"context"
	"testing"
)

func TestKnowledgeScratchFTSOperatorsAndCorpusStatistics(t *testing.T) {
	rows := []KnowledgeSearchSegment{{ID: 1, Title: "notes", Text: "run alpha alpha"}, {ID: 2, Title: "notes", Text: "running beta"}, {ID: 3, Title: "notes", Text: "alpha beta"}}
	search := func(query string) []KnowledgeSearchHit {
		t.Helper()
		hits, err := SearchKnowledgeScratch(t.Context(), rows, query)
		if err != nil {
			t.Fatalf("%q: %v", query, err)
		}
		return hits
	}
	if got := search(`alpha AND beta`); len(got) != 1 || got[0].ID != 3 {
		t.Fatalf("AND=%+v", got)
	}
	if got := search(`run`); len(got) != 1 || got[0].ID != 1 {
		t.Fatalf("default tokenizer stemming=%+v", got)
	}
	if _, err := SearchKnowledgeScratch(t.Context(), rows, `"unclosed`); err == nil {
		t.Fatal("invalid MATCH accepted")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := SearchKnowledgeScratch(ctx, rows, "alpha"); err == nil {
		t.Fatal("cancellation ignored")
	}
}
