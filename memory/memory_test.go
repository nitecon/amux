package memory

import (
	"database/sql"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	_ "modernc.org/sqlite"
)

func TestPrepareFTSQueryPinnedBoundsAndQuoting(t *testing.T) {
	cases := []struct {
		input, want string
		usable      bool
	}{
		{" \t\n", "", false}, {"hello\x00world", "", false},
		{strings.Repeat("é", 4097), "", false}, {"  " + strings.Repeat("é", 4096) + "  ", strings.Repeat("é", 4096), true},
		{"  alpha\tOR\u00a0café_42  ", "alpha OR café_42", true},
		{`foo-bar "hello" a.b`, `"foo-bar" """hello""" "a.b"`, true},
		{"a\u0345", "a\u0345", true}, // Unicode Other_Alphabetic, as in Rust char::is_alphanumeric.
		{"AND", "AND", true},
	}
	for _, tc := range cases {
		got, ok := PrepareFTSQuery(tc.input)
		if got != tc.want || ok != tc.usable {
			t.Errorf("PrepareFTSQuery(%q)=(%q,%v), want (%q,%v)", tc.input, got, ok, tc.want, tc.usable)
		}
	}
	words := make([]string, 100)
	for i := range words {
		words[i] = "word"
	}
	got, ok := PrepareFTSQuery(strings.Join(words, " "))
	if !ok || len(strings.Fields(got)) != 64 {
		t.Fatalf("token limit: %q %v", got, ok)
	}
}

func TestPreparedFTSQueryAgainstSQLite(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`CREATE VIRTUAL TABLE documents USING fts5(content, tokenize='porter unicode61'); INSERT INTO documents(content) VALUES('Running runners'),('Café résumé'),('rock-n-roll music');`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		query       string
		want        []string
		syntaxError bool
	}{
		{"run", []string{"Running runners"}, false},
		{"cafe", []string{"Café résumé"}, false},
		{"résumé", []string{"Café résumé"}, false},
		{"rock-n-roll", []string{"rock-n-roll music"}, false},
		{"run OR cafe", []string{"Running runners", "Café résumé"}, false},
		{"AND", nil, true},
	} {
		prepared, ok := PrepareFTSQuery(tc.query)
		if !ok {
			t.Fatalf("unexpected empty query %q", tc.query)
		}
		rows, err := db.Query(`SELECT content FROM documents WHERE documents MATCH ? ORDER BY rowid`, prepared)
		if tc.syntaxError {
			if err == nil {
				rows.Close()
				t.Fatalf("MATCH %q unexpectedly valid", prepared)
			}
			continue
		}
		if err != nil {
			t.Fatalf("MATCH %q: %v", prepared, err)
		}
		var got []string
		for rows.Next() {
			var content string
			if err := rows.Scan(&content); err != nil {
				t.Fatal(err)
			}
			got = append(got, content)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("MATCH %q: got %v want %v", prepared, got, tc.want)
		}
	}
}

func TestSegmentMarkdownShortAndLengthBoundary(t *testing.T) {
	short := strings.Repeat("é", shortBodyChars)
	segments := SegmentMarkdown(short)
	if len(segments) != 1 || segments[0].Body != short || segments[0].Ordinal != 0 || segments[0].HeadingPath != nil {
		t.Fatalf("short body segment = %#v", segments)
	}

	long := strings.Repeat("é", shortBodyChars+1)
	segments = SegmentMarkdown(long)
	if len(segments) != 1 || segments[0].Body != long {
		t.Fatalf("body just over short threshold = %#v", segments)
	}
}

func TestSegmentMarkdownChunksAtUnicodeHeadingBoundaries(t *testing.T) {
	body := "# Parent\r\n## Child\r\n" + strings.Repeat("é", 1700) + "\r\n### Grandchild\r\nleaf"
	segments := SegmentMarkdown(body)
	if len(segments) != 4 {
		t.Fatalf("segment count = %d, want 4", len(segments))
	}
	if segments[0].Ordinal != 0 || segments[0].HeadingPath == nil || *segments[0].HeadingPath != "Parent" || segments[0].Body != "# Parent" {
		t.Fatalf("first segment metadata = %#v", segments[0])
	}
	if segments[1].Ordinal != 1 || segments[1].HeadingPath == nil || *segments[1].HeadingPath != "Parent / Child" {
		t.Fatalf("second segment metadata = %#v", segments[1])
	}
	if got := utf8.RuneCountInString(segments[1].Body); got != maxSegmentChars {
		t.Fatalf("first chunk rune count = %d, want %d", got, maxSegmentChars)
	}
	if !utf8.ValidString(segments[1].Body) || !utf8.ValidString(segments[2].Body) {
		t.Fatal("chunk split a UTF-8 encoding")
	}
	if segments[2].Ordinal != 2 || segments[2].HeadingPath == nil || *segments[2].HeadingPath != "Parent / Child" {
		t.Fatalf("third segment metadata = %#v", segments[2])
	}
	if segments[3].Ordinal != 3 || segments[3].HeadingPath == nil || *segments[3].HeadingPath != "Parent / Child / Grandchild" || segments[3].Body != "### Grandchild\nleaf" {
		t.Fatalf("heading boundary segment = %#v", segments[3])
	}
	if combined := segments[1].Body + segments[2].Body; combined != strings.TrimSpace("## Child\n"+strings.Repeat("é", 1700)) {
		t.Fatal("Unicode chunks did not reconstruct their section")
	}
}

func TestSegmentMarkdownIgnoresNonATXHeadingsAndCapsOutput(t *testing.T) {
	body := "####### not-heading\n#\nSetext\n======\n" + strings.Repeat("x", 1200*100)
	segments := SegmentMarkdown(body)
	if len(segments) != maxSegments {
		t.Fatalf("segment count = %d, want cap %d", len(segments), maxSegments)
	}
	if segments[0].HeadingPath != nil {
		t.Fatalf("invalid ATX forms changed heading path: %#v", segments[0].HeadingPath)
	}
	for i, segment := range segments {
		if segment.Ordinal != i || utf8.RuneCountInString(segment.Body) > maxSegmentChars {
			t.Fatalf("segment %d = %#v", i, segment)
		}
	}
}

func TestProjectSearchSegmentsPreservesPinnedFieldOrder(t *testing.T) {
	got := ProjectSearchSegments(SearchDocument{
		Title:       "Title",
		Description: "Description",
		ConceptType: "project",
		Tags:        []string{"one", "two"},
		Body:        "# Heading\n" + strings.Repeat("b", 1201),
	})
	if len(got) != 1 {
		t.Fatalf("projected segments = %#v", got)
	}
	want := "Title\nDescription\nproject\none two\nHeading\n# Heading\n" + strings.Repeat("b", 1201)
	if got[0].Searchable != want {
		t.Fatalf("searchable projection = %q, want %q", got[0].Searchable, want)
	}
}

func TestCosineSimilarityMatchesPinnedFormula(t *testing.T) {
	tests := []struct {
		name            string
		a, b            []float32
		want, tolerance float32
	}{
		{name: "parallel", a: []float32{1, 2}, b: []float32{2, 4}, want: 1, tolerance: 1e-6},
		{name: "orthogonal", a: []float32{1, 0}, b: []float32{0, 1}},
		{name: "zero vector", a: []float32{0, 0}, b: []float32{1, 1}},
		// The pinned implementation zips the dot product but uses complete norms.
		{name: "mismatched dimensions", a: []float32{1, 1}, b: []float32{1}, want: 1 / math.Sqrt2, tolerance: 1e-6},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := CosineSimilarity(tt.a, tt.b); math.Abs(float64(got-tt.want)) > float64(tt.tolerance) {
				t.Errorf("CosineSimilarity(%v, %v)\n Recv: %v\n Want: %v", tt.a, tt.b, got, tt.want)
			}
		})
	}
}

func TestRetrievalOptionsValidateGraphDepth(t *testing.T) {
	for _, depth := range []int{0, 1, 2, 100} {
		if err := ValidateRetrievalRequest(RetrievalRequest{Query: "query", GraphDepth: &depth}); err != nil {
			t.Fatalf("depth %d: %v", depth, err)
		}
	}
	negative := -1
	if err := ValidateRetrievalRequest(RetrievalRequest{GraphDepth: &negative}); !errors.Is(err, ErrSearchRequest) {
		t.Fatalf("negative graph depth error=%v", err)
	}
}

func TestVectorSearchOrderLimitAndTies(t *testing.T) {
	query := []float32{1, 0}
	embeddings := []Embedding{
		{ID: "first", Vector: []float32{1, 0}},
		{ID: "second", Vector: []float32{1, 0}},
		{ID: "last", Vector: []float32{0, 1}},
	}
	got := VectorSearch(query, embeddings, 2)
	want := []ScoredID{{ID: "first", Score: 1}, {ID: "second", Score: 1}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("vector results = %#v, want %#v", got, want)
	}
	if got := VectorSearch(query, embeddings, 0); len(got) != 0 {
		t.Fatalf("zero limit returned %#v", got)
	}
}

func TestReciprocalRankFusionScoresRanksAndTies(t *testing.T) {
	bm25 := []ScoredID{{ID: "a"}, {ID: "b"}}
	vector := []ScoredID{{ID: "b"}, {ID: "a"}, {ID: "c"}}
	got := ReciprocalRankFusion(bm25, vector, 10)
	if len(got) != 3 {
		t.Fatalf("fused results count = %d", len(got))
	}
	wantScore := float32(1)/61 + float32(1)/62
	if got[0].ID != "a" || got[1].ID != "b" || got[0].Score != wantScore || got[1].Score != wantScore {
		t.Fatalf("fused top ties = %#v", got[:2])
	}
	if got[0].BM25Rank == nil || *got[0].BM25Rank != 0 || got[0].VectorRank == nil || *got[0].VectorRank != 1 {
		t.Fatalf("a ranks = %#v", got[0])
	}
	if got[1].BM25Rank == nil || *got[1].BM25Rank != 1 || got[1].VectorRank == nil || *got[1].VectorRank != 0 {
		t.Fatalf("b ranks = %#v", got[1])
	}
	if got[2].ID != "c" || got[2].Score != float32(1)/63 || got[2].BM25Rank != nil || got[2].VectorRank == nil || *got[2].VectorRank != 2 {
		t.Fatalf("vector-only result = %#v", got[2])
	}
	if got := ReciprocalRankFusion(nil, nil, 10); len(got) != 0 {
		t.Fatalf("empty fusion returned %#v", got)
	}
}

func TestDefaultScopeBoostsAndLifecycleOrdering(t *testing.T) {
	boosts := DefaultScopeBoosts("project-a")
	if boosts.ProjectFactor != 1.5 || boosts.GlobalFactor != 1.25 || boosts.GlobalProject != "__global__" {
		t.Fatalf("default boosts = %+v", boosts)
	}
	results := []ScopedResult{
		{RankedResult: RankedResult{ID: "other", Score: 0.6}, ProjectIdent: "project-b"},
		{RankedResult: RankedResult{ID: "global", Score: 0.55}, ProjectIdent: GlobalScopeIdent},
		{RankedResult: RankedResult{ID: "stale-local", Score: 0.5}, ProjectIdent: "project-a", ConceptType: "project", Tags: []string{"keep"}, Stale: true},
		{RankedResult: RankedResult{ID: "hidden-old", Score: 0.99}, ProjectIdent: "project-a", Superseded: true},
		{RankedResult: RankedResult{ID: "hidden-deprecated", Score: 0.98}, ProjectIdent: "project-a", Deprecated: true},
	}
	got := ApplyVisibilityAndBoosts(results, SearchFilter{}, boosts)
	if len(got) != 3 || got[0].ID != "global" || got[1].ID != "stale-local" || got[2].ID != "other" {
		t.Fatalf("visible boosted order = %#v", got)
	}
	if math.Abs(float64(got[0].Score-0.55*1.25)) > 1e-6 || math.Abs(float64(got[1].Score-0.5*0.9*1.5)) > 1e-6 {
		t.Fatalf("boosted scores = %v, %v", got[0].Score, got[1].Score)
	}
	localOnly := ApplyVisibilityAndBoosts(results, SearchFilter{OnlyProject: "project-a"}, boosts)
	if len(localOnly) != 1 || localOnly[0].ID != "stale-local" {
		t.Fatalf("project filter results = %#v", localOnly)
	}
	tagFiltered := ApplyVisibilityAndBoosts(results, SearchFilter{Tag: "keep", ConceptType: "project"}, boosts)
	if len(tagFiltered) != 1 || tagFiltered[0].ID != "stale-local" {
		t.Fatalf("tag/type filter results = %#v", tagFiltered)
	}
}

func TestIsStaleUsesRFC3339ExpiryBoundary(t *testing.T) {
	now := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, test := range []struct {
		value string
		want  bool
	}{
		{"", false},
		{"not-a-date", false},
		{"2025-01-02T03:04:06Z", false},
		{"2025-01-02T03:04:05Z", true},
		{"2025-01-02T04:04:05+01:00", true},
	} {
		if got := IsStale(test.value, now); got != test.want {
			t.Errorf("IsStale(%q) = %t, want %t", test.value, got, test.want)
		}
	}
}

func TestScopeBoostsDisabledPreserveInputOrderAfterStalePenalty(t *testing.T) {
	results := []ScopedResult{
		{RankedResult: RankedResult{ID: "first", Score: 0.4}, ProjectIdent: "a", Stale: true},
		{RankedResult: RankedResult{ID: "second", Score: 0.5}, ProjectIdent: "b"},
	}
	got := ApplyVisibilityAndBoosts(results, SearchFilter{}, ScopeBoosts{ProjectFactor: 1, GlobalFactor: 1})
	if got[0].ID != "first" || math.Abs(float64(got[0].Score-0.4*StaleFactor)) > 1e-6 || got[1].ID != "second" {
		t.Fatalf("disabled boosts changed order or stale score: %#v", got)
	}
}
