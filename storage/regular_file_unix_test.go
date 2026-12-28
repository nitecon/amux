//go:build unix

package storage

import (
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestReadBoundedRegularFileRejectsFIFO(t *testing.T) {
	root := t.TempDir()
	if err := unix.Mkfifo(filepath.Join(root, "fifo"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadBoundedRegularFile(t.Context(), root, "fifo", 1024); err == nil {
		t.Fatal("FIFO accepted")
	}
}
