package storage

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestReadBoundedRegularFileAndDirectory(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "files"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "files", "one.md"), []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Run("read", func(t *testing.T) {
		tests := []struct {
			name, path string
			limit      int64
			canceled   bool
			want       string
			wantErr    string
		}{
			{name: "at byte limit", path: filepath.Join("files", "one.md"), limit: 5, want: "hello"},
			{name: "above byte limit", path: filepath.Join("files", "one.md"), limit: 4, wantErr: "file exceeds byte limit"},
			{name: "parent traversal", path: filepath.FromSlash("files/../files/one.md"), limit: 10, wantErr: "parent components"},
			{name: "directory", path: "files", limit: 10, wantErr: "not a regular file"},
			{name: "canceled", path: "files/one.md", limit: 10, canceled: true, wantErr: "context canceled"},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				ctx := t.Context()
				if tt.canceled {
					canceled, cancel := context.WithCancel(ctx)
					cancel()
					ctx = canceled
				}
				got, err := ReadBoundedRegularFile(ctx, root, tt.path, tt.limit)
				if tt.wantErr != "" {
					if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
						t.Errorf("ReadBoundedRegularFile(%q, %d) error\n Recv: %v\n Want: error containing %q", tt.path, tt.limit, err, tt.wantErr)
					}
					return
				}
				if err != nil || string(got) != tt.want {
					t.Errorf("ReadBoundedRegularFile(%q, %d)\n Recv: %q, %v\n Want: %q, nil", tt.path, tt.limit, got, err, tt.want)
				}
			})
		}
	})
	t.Run("list", func(t *testing.T) {
		tests := []struct {
			name    string
			files   []string
			limit   int
			want    []string
			wantErr string
		}{
			{name: "within entry limit", files: []string{"one.md"}, limit: 2, want: []string{"one.md"}},
			{name: "above entry limit", files: []string{"one.md", "two.md"}, limit: 1, wantErr: "directory exceeds entry limit"},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				dir := t.TempDir()
				for _, name := range tt.files {
					if err := os.WriteFile(filepath.Join(dir, name), nil, 0600); err != nil {
						t.Fatal(err)
					}
				}
				got, err := ListRegularDirectory(t.Context(), dir, ".", tt.limit)
				if tt.wantErr != "" {
					if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
						t.Errorf("ListRegularDirectory(%d) error\n Recv: %v\n Want: error containing %q", tt.limit, err, tt.wantErr)
					}
					return
				}
				if err != nil || !slices.Equal(got, tt.want) {
					t.Errorf("ListRegularDirectory(%d)\n Recv: %v, %v\n Want: %v, nil", tt.limit, got, err, tt.want)
				}
			})
		}
	})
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
