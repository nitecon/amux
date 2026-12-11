package storage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckNewFilesReadOnlyAndWrite(t *testing.T) {
	root := t.TempDir()
	files := map[string][]byte{filepath.Join("nested", "a.md"): []byte("first"), "z.md": []byte("last")}
	if err := CheckNewFiles(t.Context(), root, filepath.Join("missing", "target"), files); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "missing")); !os.IsNotExist(err) {
		t.Fatalf("preflight created path: %v", err)
	}
	if err := WriteNewFiles(t.Context(), root, filepath.Join("missing", "target"), files); err != nil {
		t.Fatal(err)
	}
	if err := CheckNewFiles(t.Context(), root, filepath.Join("missing", "target"), files); err == nil {
		t.Fatal("existing output accepted")
	}
	data, err := os.ReadFile(filepath.Join(root, "missing", "target", "nested", "a.md"))
	if err != nil || string(data) != "first" {
		t.Fatalf("data=%q err=%v", data, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := CheckNewFiles(ctx, root, "cancel", files); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled preflight: %v", err)
	}
	if err := WriteNewFiles(ctx, root, "cancel", files); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled write: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "cancel")); !os.IsNotExist(err) {
		t.Fatalf("canceled operation created path: %v", err)
	}
}
func TestCheckNewFilesRejectsCollisionsAndEscapes(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "out"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "out", "block"), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		directory string
		files     map[string][]byte
		want      string
	}{
		{"out", map[string][]byte{"block": nil}, "destination already exists"},
		{"out", map[string][]byte{filepath.Join("block", "a"): nil}, "destination parent is not a directory"},
		{filepath.Join("out", "block", "missing"), map[string][]byte{"a": nil}, "destination parent is not a directory"},
		{"out", map[string][]byte{"a": nil, filepath.Join("a", "b"): nil}, "destination path conflicts with parent file"},
		{filepath.Join("..", "escape"), map[string][]byte{"a": nil}, "invalid destination directory"},
	} {
		if err := CheckNewFiles(t.Context(), root, tc.directory, tc.files); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("check %q %v: %v; expected %q", tc.directory, tc.files, err, tc.want)
		}
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "out", "escape")); err == nil {
		for _, tc := range []struct {
			directory string
			files     map[string][]byte
		}{{filepath.Join("out", "escape", "new"), map[string][]byte{"a": nil}}, {"out", map[string][]byte{filepath.Join("escape", "new", "a"): nil}}} {
			if err := CheckNewFiles(t.Context(), root, tc.directory, tc.files); err == nil {
				t.Errorf("accepted escaping symlink in %q", tc.directory)
			}
		}
		if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
			t.Fatalf("outside changed: %v %v", entries, err)
		}
	}
}
