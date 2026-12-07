package storage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestCheckNewFilesReadOnlyAndWrite(t *testing.T) {
	root := t.TempDir()
	files := map[string][]byte{"nested/a.md": []byte("first"), "z.md": []byte("last")}
	if err := CheckNewFiles(t.Context(), root, "missing/target", files); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "missing")); !os.IsNotExist(err) {
		t.Fatalf("preflight created path: %v", err)
	}
	if err := WriteNewFiles(t.Context(), root, "missing/target", files); err != nil {
		t.Fatal(err)
	}
	if err := CheckNewFiles(t.Context(), root, "missing/target", files); err == nil {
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
	}{
		{"out", map[string][]byte{"block": nil}}, {"out", map[string][]byte{"block/a": nil}}, {"out/block/missing", map[string][]byte{"a": nil}}, {"out", map[string][]byte{"a": nil, "a/b": nil}}, {"../escape", map[string][]byte{"a": nil}},
	} {
		if err := CheckNewFiles(t.Context(), root, tc.directory, tc.files); err == nil {
			t.Errorf("accepted %q: %v", tc.directory, tc.files)
		}
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "out", "escape")); err == nil {
		for _, tc := range []struct {
			directory string
			files     map[string][]byte
		}{{"out/escape/new", map[string][]byte{"a": nil}}, {"out", map[string][]byte{"escape/new/a": nil}}} {
			if err := CheckNewFiles(t.Context(), root, tc.directory, tc.files); err == nil {
				t.Errorf("accepted escaping symlink in %q", tc.directory)
			}
		}
		if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
			t.Fatalf("outside changed: %v %v", entries, err)
		}
	}
}
