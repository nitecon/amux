package mcp

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFilesystemToolArgumentsAndDefaults(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "visible"), []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".hidden"), []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, args string
		fail       bool
		contains   string
	}{
		{"list", `{}`, false, "visible"},
		{"list", `{"show_hidden":true}`, false, ".hidden"},
		{"tree", `{"depth":0,"max_files":0}`, false, ""},
		{"tree", `{"depth":null}`, false, "visible"},
		{"project_summary", `{}`, false, "Files:"},
		{"tree", `{"depth":"3"}`, true, ""},
		{"tree", `{"depth":-1}`, true, ""},
		{"list", `{"sizes":"true"}`, true, ""},
		{"list", `[]`, true, ""},
		{"file_ops", `{}`, true, ""},
		{"file_ops", `{"operation":"copy","src":"visible"}`, true, ""},
		{"file_ops", `{"operation":"bad","src":"visible"}`, true, ""},
		{"file_ops", `{"operation":"remove","src":""}`, true, ""},
		{"file_ops", `{"operation":"copy","src":"visible","dst":""}`, true, ""},
	} {
		got := callFilesystemTool(context.Background(), dir, tc.name, json.RawMessage(tc.args))
		if got.IsError != tc.fail || len(got.Content) != 1 || !strings.Contains(got.Content[0].Text, tc.contains) {
			t.Errorf("%s %s: %+v", tc.name, tc.args, got)
		}
	}
	if content, err := os.ReadFile(filepath.Join(dir, "visible")); err != nil || string(content) != "data" {
		t.Fatalf("invalid mutation changed checkout content: %q %v", content, err)
	}
}
