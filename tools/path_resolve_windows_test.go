package tools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWindowsResolvedPathMatchesFilesystem(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"file.txt", "branch/file.txt"} {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	long := filepath.Join(root, strings.Repeat("long", 50), strings.Repeat("nested", 20), "file.txt")
	if err := os.MkdirAll(filepath.Dir(long), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(long, []byte("long"), 0600); err != nil {
		t.Fatal(err)
	}
	paths := []string{filepath.Join(root, "file.txt"), long}
	if len(filepath.VolumeName(root)) == 2 {
		paths = append(paths, `\\?\`+filepath.Join(root, "file.txt"))
		paths = append(paths, `\\.\`+filepath.Join(root, "file.txt"))
	}
	if err := os.MkdirAll(filepath.Join(root, "branch", "nested"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "branch", "nested"), filepath.Join(root, "alias")); err == nil {
		paths = append(paths, root+`\alias\..\file.txt`)
		if len(filepath.VolumeName(root)) == 2 {
			paths = append(paths, `\\?\`+root+`\alias\..\file.txt`)
		}
	} else {
		t.Logf("symlink cases unavailable: %v", err)
	}
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			actual, actualErr := os.Stat(path)
			resolved, err := resolveFilesystemPath(path)
			if (actualErr != nil) != (err != nil) {
				t.Fatalf("stat=%v resolve=%q err=%v", actualErr, resolved, err)
			}
			if actualErr != nil {
				return
			}
			info, err := os.Stat(resolved)
			if err != nil || !os.SameFile(actual, info) {
				t.Fatalf("resolved=%q err=%v does not identify actual target", resolved, err)
			}
		})
	}
}

func TestWindowsFinalPathKeepsAbsoluteNamespace(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{`\\?\C:\dir\file`, `C:\dir\file`},
		{`\\?\UNC\server\share\file`, `\\server\share\file`},
		{`\\?\Volume{01234567-89ab-cdef-0123-456789abcdef}\file`, `\\?\Volume{01234567-89ab-cdef-0123-456789abcdef}\file`},
	} {
		if got := ordinaryFilesystemPath(tc.input); got != tc.want || !filepath.IsAbs(got) {
			t.Errorf("final path %q became %q, want absolute %q", tc.input, got, tc.want)
		}
	}
}
