package storage

import (
	"context"
	"testing"
)

func TestFindSpecSourceTaskUsesExactLiteralLines(t *testing.T) {
	store := taskStore(t)
	ctx := context.Background()
	details := "Source:\nsource_spec_artifact_id: art_\nsource_spec_version_id: ver_\nmanifest_item_id: T0010\n\n"
	prefix, err := store.InsertTask(ctx, TaskInsert{Project: "tasks", Title: "Prefix", Reporter: "fixture", Details: stringPointerForStorageTest(details)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	details = "Source:\nsource_spec_artifact_id: art_%\nsource_spec_version_id: ver_%\nmanifest_item_id: T001%\n\n"
	wildcard, err := store.InsertTask(ctx, TaskInsert{Project: "tasks", Title: "Literal", Reporter: "fixture", Details: stringPointerForStorageTest(details)}, nil)
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name, artifact, version, item, wantID string
	}{
		{name: "prefix rejected", artifact: "art_", version: "ver_", item: "T001"},
		{name: "literal punctuation", artifact: "art_%", version: "ver_%", item: "T001%", wantID: wildcard.ID},
		{name: "exact item", artifact: "art_", version: "ver_", item: "T0010", wantID: prefix.ID},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := findSpecSourceTask(ctx, store.db, "tasks", tt.artifact, tt.version, tt.item)
			if err != nil || (got == nil) != (tt.wantID == "") || got != nil && got.ID != tt.wantID {
				t.Errorf("findSpecSourceTask(%q, %q, %q)\n Recv: %#v, %v\n Want: task ID %#v, nil", tt.artifact, tt.version, tt.item, got, err, tt.wantID)
			}
		})
	}

	lineTests := []struct {
		name, details, line string
		want                bool
	}{
		{name: "line prefix rejected", details: "manifest_item_id: T0010\n", line: "manifest_item_id: T001"},
		{name: "exact line with CRLF", details: "manifest_item_id: T001%\r\n", line: "manifest_item_id: T001%", want: true},
	}
	for _, tt := range lineTests {
		t.Run(tt.name, func(t *testing.T) {
			if got := hasExactDetailsLine(tt.details, tt.line); got != tt.want {
				t.Errorf("hasExactDetailsLine(%q, %q)\n Recv: %#v\n Want: %#v", tt.details, tt.line, got, tt.want)
			}
		})
	}
}

func stringPointerForStorageTest(value string) *string { return &value }
