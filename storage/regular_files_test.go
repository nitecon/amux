package storage

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadBoundedRegularFileAndDirectory(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "files"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "files", "one.md"), []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	names, err := ListRegularDirectory(ctx, root, "files", 2)
	if err != nil || len(names) != 1 || names[0] != "one.md" {
		t.Fatalf("names=%v err=%v", names, err)
	}
	data, err := ReadBoundedRegularFile(ctx, root, filepath.Join("files", "one.md"), 5)
	if err != nil || string(data) != "hello" {
		t.Fatalf("data=%q err=%v", data, err)
	}
	if _, err = ReadBoundedRegularFile(ctx, root, filepath.Join("files", "one.md"), 4); err == nil {
		t.Fatal("oversized file accepted")
	}
	if _, err = ReadBoundedRegularFile(ctx, root, filepath.FromSlash("files/../files/one.md"), 10); err == nil {
		t.Fatal("parent traversal accepted")
	}
	if _, err = ReadBoundedRegularFile(ctx, root, "files", 10); err == nil {
		t.Fatal("directory accepted as regular file")
	}
	if err = os.WriteFile(filepath.Join(root, "files", "two.md"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = ListRegularDirectory(ctx, root, "files", 1); err == nil {
		t.Fatal("entry limit ignored")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err = ReadBoundedRegularFile(canceled, root, "files/one.md", 10); err == nil {
		t.Fatal("cancellation ignored")
	}
}
func TestReadBoundedRegularFileRejectsSymlinks(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.md"), []byte("secret"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if _, err := ReadBoundedRegularFile(t.Context(), root, filepath.Join("link", "secret.md"), 100); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("escaping link error=%v", err)
	}
}
