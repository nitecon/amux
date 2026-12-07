package tools

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestPatternsReferenceParity(t *testing.T) {
	binary := os.Getenv("AMUX_REFERENCE_AGENT_TOOLS")
	if binary == "" {
		t.Skip("AMUX_REFERENCE_AGENT_TOOLS not set")
	}
	fixtures := []struct {
		name, text string
		extra      []string
		overrides  PatternOverrides
	}{
		{"one.json", `{"title":"Alpha","body":"Body"}`, nil, PatternOverrides{}},
		{"date.yaml", "title: Date\nbody: 2026-01-01\n", nil, PatternOverrides{}},
		{"many.yaml", "patterns:\n  - title: First\n    body: x\n    categories: [a, b]\n  - title: Second\n    slug: two\n    body: y\n", nil, PatternOverrides{}},
		{"catalog.md", "# Catalog\n## First\n### Scope\nOne\nTwo\n\n<!-- pattern-slug: go-sample -->\n```\n## Ignore\n```\n## Next\n<!-- pattern-slug: fullstack-app -->\nbody\n", nil, PatternOverrides{}},
		{"unicode.md", "\u2003## Unicode\n<!-- pattern-slug: go-unicode -->\nbody\u00a0\u2003\n", nil, PatternOverrides{}},
		{"plain", "title: Alpha\nbody: Hi\n", []string{"--label", "go", "--category", "cat", "--author", "a"}, PatternOverrides{Labels: []string{"go"}, Categories: []string{"cat"}, Author: patternString("a")}},
	}
	for _, tc := range fixtures {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, tc.name)
			if err := os.WriteFile(path, []byte(tc.text), 0600); err != nil {
				t.Fatal(err)
			}
			args := append([]string{"patterns", "preview", "--file", path}, tc.extra...)
			cmd := exec.CommandContext(t.Context(), binary, args...)
			cmd.Env = referenceAgentToolsEnv(t)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			expected, err := cmd.Output()
			if err != nil || stderr.Len() != 0 {
				t.Fatalf("reference: %v %s", err, stderr.String())
			}
			patterns, err := LoadPatterns(t.Context(), dir, tc.name, tc.overrides)
			if err != nil {
				t.Fatal(err)
			}
			got, err := PreviewPatterns(patterns)
			if err != nil {
				t.Fatal(err)
			}
			if got != string(expected) {
				t.Fatalf("native:\n%s\nreference:\n%s", got, expected)
			}
			cmd = exec.CommandContext(t.Context(), binary, "patterns", "validate", "--file", path)
			cmd.Env = referenceAgentToolsEnv(t)
			stderr.Reset()
			cmd.Stderr = &stderr
			expected, err = cmd.Output()
			if err != nil || stderr.Len() != 0 || string(expected) != fmt.Sprintf("valid pattern publish file: %d pattern(s)\n", len(patterns)) {
				t.Fatalf("reference validation: %q stderr=%q err=%v", expected, stderr.String(), err)
			}
		})
	}
}
func patternString(s string) *string { return &s }
func TestPatternsRejectInvalidInputs(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct{ name, text, want string }{{"missing.json", `{"title":"A"}`, "missing"}, {"empty.json", `[]`, "does not contain"}, {"dup.json", `[{"title":"A","body":"x","slug":"same"},{"title":"B","body":"y","slug":"same"}]`, "duplicate pattern slug"}, {"empty.yaml", "title: ' '\nbody: x\n", "title must not be empty"}} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(filepath.Join(dir, tc.name), []byte(tc.text), 0600); err != nil {
				t.Fatal(err)
			}
			_, err := LoadPatterns(context.Background(), dir, tc.name, PatternOverrides{})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v", err)
			}
		})
	}
}
