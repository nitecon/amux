package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/nitecon/amux/storage"
)

// RefreshIndex replaces the native checkout snapshot. Both values of rebuild
// refresh the full snapshot; neither removes unrelated or legacy data.
func RefreshIndex(ctx context.Context, gateway IndexWriter, project, directory string, path *string, rebuild bool) (string, error) {
	return (CheckoutTools{}).RefreshIndex(ctx, gateway, project, directory, path, rebuild)
}

func (ops CheckoutTools) RefreshIndex(ctx context.Context, gateway IndexWriter, project, directory string, path *string, rebuild bool) (string, error) {
	target := "."
	if path != nil {
		target = *path
	}
	root, err := absoluteCheckoutPath(directory, target)
	if err != nil {
		return "", err
	}
	var index *storage.CodeIndex
	if gateway == nil {
		index, err = localIndex(ctx, root)
	} else {
		index, err = ops.Index(ctx, gateway, project, root)
	}
	if err != nil {
		return "", err
	}
	count := 0
	for _, f := range index.Files {
		var records []SymbolRecord
		if err = json.Unmarshal(f.Symbols, &records); err != nil {
			return "", err
		}
		count += len(records)
	}
	label := index.ProjectIdent
	if gateway == nil {
		label = "local checkout"
	}
	return fmt.Sprintf("Indexed %d files and %d symbols for %s (%s).\n", len(index.Files), count, label, index.ContentFingerprint), nil
}

type FindFilesOptions struct {
	Pattern, Extension *string
	MinSize, MaxSize   *uint64
	Limit              uint64
}

// FindFiles searches current checkout metadata without requiring a gateway.
func FindFiles(ctx context.Context, directory string, o FindFilesOptions) (string, error) {
	if o.Limit > uint64(math.MaxInt) || (o.MinSize != nil && *o.MinSize > math.MaxInt64) || (o.MaxSize != nil && *o.MaxSize > math.MaxInt64) {
		return "", fmt.Errorf("file query value exceeds supported range")
	}
	root, err := absoluteCheckoutPath(directory, ".")
	if err != nil {
		return "", err
	}
	if resolved, e := resolveFilesystemPath(root); e == nil {
		root = resolved
	}
	if info, e := os.Stat(root); e != nil {
		return "", e
	} else if !info.IsDir() {
		return "", fmt.Errorf("path must be a directory")
	}
	type match struct {
		path     string
		modified int64
	}
	var matches []match
	err = walkCheckout(ctx, root, -1, func(relative string, entry os.DirEntry) {
		info, ok := checkoutFileInfo(root, relative)
		if !ok {
			return
		}
		path := filepath.ToSlash(relative)
		if o.Pattern != nil && !sqliteLike(path, "%"+*o.Pattern+"%") {
			return
		}
		ext := fileExtension(path)
		if o.Extension != nil && ext != *o.Extension {
			return
		}
		size := uint64(info.Size())
		if o.MinSize != nil && size < *o.MinSize {
			return
		}
		if o.MaxSize != nil && size > *o.MaxSize {
			return
		}
		matches = append(matches, match{path, info.ModTime().Unix()})
	})
	if err != nil {
		return "", err
	}
	sort.SliceStable(matches, func(i, j int) bool { return matches[i].modified > matches[j].modified })
	var out strings.Builder
	for i, item := range matches {
		if uint64(i) >= o.Limit {
			break
		}
		fmt.Fprintln(&out, item.path)
	}
	if out.Len() == 0 {
		return "No files found", nil
	}
	return out.String(), nil
}
