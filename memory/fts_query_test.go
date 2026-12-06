package memory

import (
	"database/sql"
	"reflect"
	"strings"
	"testing"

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
