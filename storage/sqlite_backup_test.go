package storage

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSaveSQLiteExportPreservesSourceAndRetry(t *testing.T) {
	source := legacyMemoryFixture(t)
	digest := legacyMemoryFileHash(t, source)
	destination := filepath.Join(t.TempDir(), "backup", "source.sqlite")
	for range 2 {
		if err := SaveSQLiteExport(t.Context(), source, destination, digest); err != nil {
			t.Fatal(err)
		}
	}
	if got := legacyMemoryFileHash(t, destination); got != digest {
		t.Fatal("backup differs")
	}
	if got := legacyMemoryFileHash(t, source); got != digest {
		t.Fatal("source changed")
	}
	if err := SaveSQLiteExport(t.Context(), source, source, digest); err == nil {
		t.Fatal("accepted source as backup")
	}
	if err := os.WriteFile(destination, []byte("different"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := SaveSQLiteExport(t.Context(), source, destination, digest); err == nil {
		t.Fatal("overwrote conflicting backup")
	}
	bytes, err := os.ReadFile(destination)
	if err != nil || string(bytes) != "different" {
		t.Fatal("backup changed")
	}
}

func TestSaveSQLiteExportRejectsHardLinkedSource(t *testing.T) {
	source := legacyMemoryFixture(t)
	destination := filepath.Join(t.TempDir(), "alias.sqlite")
	if err := os.Link(source, destination); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}
	if err := SaveSQLiteExport(t.Context(), source, destination, legacyMemoryFileHash(t, source)); err == nil {
		t.Fatal("accepted source hardlink as independent backup")
	}
}
