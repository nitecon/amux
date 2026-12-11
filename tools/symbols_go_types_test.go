package tools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGoTypeDeclarationsAndKindFilter(t *testing.T) {
	dir := t.TempDir()
	source := "package shape\n\ntype Circle struct{ R float64 }\n\ntype Shape interface{ Area() float64 }\n\ntype (\n\tID   int\n\tName = string\n)\n\nfunc (c Circle) Area() float64 { return c.R }\n\nfunc Area() float64 { return 1 }\n"
	if err := os.WriteFile(filepath.Join(dir, "shape.go"), []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := Symbols(t.Context(), dir, "shape.go", "")
	if err != nil {
		t.Fatal(err)
	}
	want := "struct     Circle                         shape.go:3-3\n" +
		"interface  Shape                          shape.go:5-5\n" +
		"type       ID                             shape.go:8-8\n" +
		"type       Name                           shape.go:9-9\n" +
		"method     Area                           shape.go:12-12\n" +
		"fn         Area                           shape.go:14-14\n"
	if got != want {
		t.Fatalf("symbols:\n%s\nwant:\n%s", got, want)
	}
	if got, err := Symbols(t.Context(), dir, "shape.go", "fn"); err != nil || got != "fn         Area                           shape.go:14-14\n" {
		t.Fatalf("filtered symbols = %q, %v", got, err)
	}
	if got, err := Symbol(t.Context(), dir, "Area", "shape.go", "fn"); err != nil || !strings.HasPrefix(got, "// fn Area (shape.go:14-14)") {
		t.Fatalf("filtered symbol = %q, %v", got, err)
	}
	if got, err := Symbol(t.Context(), dir, "Circle", "shape.go", ""); err != nil || !strings.Contains(got, "3 | type Circle struct{ R float64 }") {
		t.Fatalf("type symbol = %q, %v", got, err)
	}
	if _, err := Symbol(t.Context(), dir, "Area", "shape.go", "struct"); err == nil {
		t.Fatal("a kind with no matching symbol must not resolve")
	}
}

func TestResolveAmbiguityListsCandidates(t *testing.T) {
	snapshot := &KnowledgeSnapshot{Resources: []KnowledgeResource{
		{URI: "symbol://p/a.go#Area:fn", Title: "Area", Kind: "symbol/fn", Authority: "derived"},
		{URI: "symbol://p/b.go#Area:fn", Title: "Area", Kind: "symbol/fn", Authority: "derived"},
	}}
	_, err := snapshot.Resolve("Area")
	want := `knowledge resource "Area" is ambiguous; candidates: symbol://p/a.go#Area:fn (symbol/fn), symbol://p/b.go#Area:fn (symbol/fn)`
	if err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %s", err, want)
	}
}
