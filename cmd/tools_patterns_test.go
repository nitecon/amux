package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestToolsPatternsOfflineCommands(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "pattern.yaml"), []byte("title: Example\nbody: text\ncategories: [local]\n"), 0600); err != nil {
		t.Fatal(err)
	}
	output, err := runMemoryCLI(t.Context(), "tools", "--directory", dir, "patterns", "validate", "--file", "pattern.yaml")
	if err != nil || output != "valid pattern publish file: 1 pattern(s)\n" {
		t.Fatalf("validate=%q %v", output, err)
	}
	output, err = runMemoryCLI(t.Context(), "tools", "--directory", dir, "patterns", "preview", "--file", "pattern.yaml", "--title", "New", "--category", "other")
	if err != nil || !strings.Contains(output, `"title": "New"`) || !strings.Contains(output, `"other"`) {
		t.Fatalf("preview=%q %v", output, err)
	}
}
