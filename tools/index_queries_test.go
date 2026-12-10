package tools

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nitecon/amux/storage"
)

func TestSymbolKindFilterBeforeLimit(t *testing.T) {
	symbols := []SymbolRecord{{Name: "Needle", Kind: "fn", File: "x.go"}, {Name: "NeedleLong", Kind: "struct", File: "x.go"}}
	raw, _ := json.Marshal(symbols)
	index := &storage.CodeIndex{Files: []storage.CodeIndexFile{{Path: "x.go", Symbols: raw}}}
	kind := "struct"
	found, err := findIndexedSymbols(t.Context(), index, "Needle", "", &kind, 1)
	if err != nil || len(found) != 1 || found[0].Name != "NeedleLong" {
		t.Fatalf("filtered: %+v %v", found, err)
	}
	kind = ""
	found, err = findIndexedSymbols(t.Context(), index, "Needle", "", &kind, 1)
	if err != nil || len(found) != 0 {
		t.Fatalf("empty kind: %+v %v", found, err)
	}
	found, err = findIndexedSymbols(t.Context(), index, "Needle", "", nil, 1)
	if err != nil || len(found) != 1 || found[0].Name != "Needle" {
		t.Fatalf("unfiltered: %+v %v", found, err)
	}
}
func TestFindFilesFreshMetadataAndFilters(t *testing.T) {
	root := t.TempDir()
	for _, f := range []struct {
		name, body string
		seconds    int64
	}{{"alpha.go", "123", 10}, {"beta.GO", "12345", 20}, {"readme", "1", 30}} {
		p := filepath.Join(root, f.name)
		if err := os.WriteFile(p, []byte(f.body), 0600); err != nil {
			t.Fatal(err)
		}
		when := time.Unix(f.seconds, 0)
		if err := os.Chtimes(p, when, when); err != nil {
			t.Fatal(err)
		}
	}
	all, err := FindFiles(context.Background(), root, FindFilesOptions{Limit: 20})
	if err != nil || all != "readme\nbeta.GO\nalpha.go\n" {
		t.Fatalf("all=%q %v", all, err)
	}
	ext := "go"
	min := uint64(3)
	filtered, err := FindFiles(t.Context(), root, FindFilesOptions{Extension: &ext, MinSize: &min, Limit: 1})
	if err != nil || filtered != "alpha.go\n" {
		t.Fatalf("filter=%q %v", filtered, err)
	}
	empty := ""
	filtered, err = FindFiles(t.Context(), root, FindFilesOptions{Extension: &empty, Limit: 20})
	if err != nil || filtered != "readme\n" {
		t.Fatalf("empty extension=%q %v", filtered, err)
	}
	zero, err := FindFiles(t.Context(), root, FindFilesOptions{Limit: 0})
	if err != nil || zero != "No files found" {
		t.Fatalf("zero=%q %v", zero, err)
	}
	huge := uint64(math.MaxUint64)
	if _, err = FindFiles(t.Context(), root, FindFilesOptions{MinSize: &huge, Limit: 20}); err == nil {
		t.Fatal("oversized size accepted")
	}
	if err = os.WriteFile(filepath.Join(root, "new.go"), []byte("abc"), 0600); err != nil {
		t.Fatal(err)
	}
	result, err := FindFiles(t.Context(), root, FindFilesOptions{Extension: &ext, Limit: 20})
	if err != nil || !strings.Contains(result, "new.go\n") {
		t.Fatalf("new=%q %v", result, err)
	}
}
