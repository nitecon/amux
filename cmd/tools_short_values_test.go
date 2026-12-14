package main

import (
	"slices"
	"strings"
	"testing"
)

func TestSplitToolsShortValues(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"amux tools grep -C1 needle", "amux tools grep -C 1 needle"},
		{"amux tools grep -iC1 needle", "amux tools grep -iC 1 needle"},
		{"amux tools grep -il needle", "amux tools grep -il needle"},
		{"amux tools refs -l5 Area", "amux tools refs -l 5 Area"},
		{"amux tools tree -d1 -m5", "amux tools tree -d 1 -m 5"},
		{"amux tools graph -dout -D2 Area", "amux tools graph -d out -D 2 Area"},
		{"amux tools symbol -fshape.go Area", "amux tools symbol -f shape.go Area"},
		{"amux tools tree -depth 2", "amux tools tree -depth 2"},
		{"amux tools sed -n 5,10p file", "amux tools sed -n 5,10p file"},
		{"amux tools sed --replace -C1 --regex a file", "amux tools sed --replace -C1 --regex a file"},
		{"amux tools grep -- -C1", "amux tools grep -- -C1"},
		{"amux tools grep -Z1 needle", "amux tools grep -Z1 needle"},
		{"amux --migrate tools grep -C1", "amux --migrate tools grep -C1"},
		{"amux memory search -l5 query", "amux memory search -l5 query"},
	} {
		got := splitToolsShortValues(newCommand(), strings.Fields(tc.in))
		if !slices.Equal(got, strings.Fields(tc.want)) {
			t.Errorf("%q: got %q, want %q", tc.in, got, tc.want)
		}
	}
}
