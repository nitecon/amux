//go:build unix

package tools

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestLoadKnowledgeBundleRejectsFIFO(t *testing.T) {
	root := t.TempDir()
	if err := unix.Mkfifo(filepath.Join(root, "blocked.md"), 0600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := LoadKnowledgeBundle(context.Background(), root); done <- err }()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "not a regular file") {
			t.Fatalf("FIFO: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("loader blocked opening FIFO")
	}
	// Exercise the descriptor open used after enumeration as well: a regular
	// file may be replaced by a FIFO between the two checks.
	done = make(chan error, 1)
	go func() {
		file, err := openKnowledgeFile(filepath.Join(root, "blocked.md"))
		if err == nil {
			var info os.FileInfo
			info, err = file.Stat()
			file.Close()
			if err == nil && info.Mode().IsRegular() {
				err = fmt.Errorf("FIFO reported as regular")
			}
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("descriptor open blocked on replacement FIFO")
	}
}

func TestIndexedKnowledgeRejectsReplacementFIFO(t *testing.T) {
	path := filepath.Join(t.TempDir(), "source.md")
	if err := os.WriteFile(path, []byte("indexed source"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := hashIndexFile(context.Background(), path); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}
	for name, read := range map[string]func() error{
		"hash":     func() error { _, err := hashIndexFile(context.Background(), path); return err },
		"snapshot": func() error { _, err := readKnowledgeSource(path); return err },
	} {
		t.Run(name, func(t *testing.T) {
			done := make(chan error, 1)
			go func() { done <- read() }()
			select {
			case err := <-done:
				if err == nil || !strings.Contains(err.Error(), "not a regular file") {
					t.Fatalf("FIFO: %v", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("indexed source read blocked on FIFO")
			}
		})
	}
}
