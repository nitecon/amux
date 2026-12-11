package tools

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nitecon/amux/storage"
)

type patternFixture struct {
	calls int
	fail  int
	get   *storage.Pattern
}

func (p *patternFixture) Get(context.Context, string) (*storage.Pattern, error) {
	return p.get, nil
}

func TestPatternUseRejectsInvalidFileAndKeepsInput(t *testing.T) {
	dir := t.TempDir()
	fixture := &patternFixture{get: &storage.Pattern{ID: "canonical", Slug: "slug"}}
	paths := []string{`src\file.go`, "#comment"}
	if _, err := UsePattern(t.Context(), fixture, dir, "slug", paths); err == nil {
		t.Fatal("invalid association accepted")
	}
	if paths[0] != `src\file.go` {
		t.Fatal("caller paths mutated")
	}
	if _, err := os.Stat(filepath.Join(dir, ".patterns")); !os.IsNotExist(err) {
		t.Fatalf("invalid file written: %v", err)
	}
}

func TestPatternUseKeepsFileWhenAssociationCannotRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".patterns")
	const original = "untouched\n"
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	fixture := &patternFixture{get: &storage.Pattern{ID: "canonical", Slug: "slug"}}
	if _, err := UsePattern(t.Context(), fixture, dir, "slug", []string{"src\nother"}); err == nil {
		t.Fatal("association became an extra pattern entry")
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != original {
		t.Fatalf("association changed existing file: %q %v", got, err)
	}
}
func (p *patternFixture) Create(_ context.Context, in Pattern) (*storage.Pattern, error) {
	p.calls++
	if p.calls == p.fail {
		return nil, errors.New("outcome uncertain; inspect")
	}
	return &storage.Pattern{ID: "confirmed", Slug: "confirmed", Title: in.Title}, nil
}
func (p *patternFixture) Update(context.Context, string, Pattern) (*storage.Pattern, error) {
	panic("unexpected update")
}
func TestPatternPublishPreservesPartialOutcomes(t *testing.T) {
	dir := t.TempDir()
	source := `[{"title":"A","body":"one"},{"title":"B","body":"two"},{"title":"C","body":"three"}]`
	if err := os.WriteFile(filepath.Join(dir, "catalog.json"), []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	fixture := &patternFixture{fail: 2}
	got, err := PublishPatterns(t.Context(), fixture, dir, "catalog.json", PatternOverrides{})
	if err == nil || !strings.Contains(err.Error(), "inspect") || fixture.calls != 2 || got.Created != 1 || len(got.Items) != 1 || got.Items[0].Pattern.ID != "confirmed" {
		t.Fatalf("result=%+v calls=%d err=%v", got, fixture.calls, err)
	}
}
func TestPatternUsages(t *testing.T) {
	items, err := PatternUsages("one: a, b\none:\n  - b\n  - c\n\ntwo\n")
	if err != nil || !reflect.DeepEqual(items, []PatternUsage{{ID: "one", Paths: []string{"a", "b", "c"}}, {ID: "two", Paths: []string{}}}) {
		t.Fatalf("%+v %v", items, err)
	}
	for _, bad := range []string{"# no\n", "  - orphan\n", "one:\n  nonsense\n", "one:\n  - # no\n"} {
		if _, err := PatternUsages(bad); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}
