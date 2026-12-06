// Summary formatting is adapted from agent-tools v2.0.0 (Apache-2.0).
// This Go implementation changes the original Rust source.
package tools

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Summary reports current checkout file metadata. Unlike the reference's
// persisted summary, it reads the checkout on each call so edits are visible.
func Summary(ctx context.Context, directory, path string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if path == "" {
		path = "."
	}
	root := path
	if !filepath.IsAbs(root) {
		root = filepath.Join(directory, root)
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	if info, err := os.Stat(root); err == nil && info.Mode().IsRegular() {
		return "", fmt.Errorf("Error: path must identify a project resource\n")
	}
	files := make(map[string]int64)
	err = walkCheckout(ctx, root, -1, func(relative string, entry os.DirEntry) {
		full := filepath.Join(root, relative)
		info, err := os.Stat(full)
		if err != nil || !info.Mode().IsRegular() {
			return
		}
		canonical, err := filepath.EvalSymlinks(full)
		if err != nil || !withinDirectory(root, canonical) {
			return
		}
		files[filepath.ToSlash(relative)] = info.Size()
	})
	if err != nil {
		return "", err
	}
	type extensionTotal struct {
		extension string
		count     int
		size      int64
	}
	extensions := make(map[string]*extensionTotal)
	paths := make([]string, 0, len(files))
	var totalSize int64
	for file, size := range files {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		paths = append(paths, file)
		totalSize += size
		base := filepath.Base(file)
		ext := strings.TrimPrefix(filepath.Ext(base), ".")
		if strings.HasPrefix(base, ".") && !strings.Contains(base[1:], ".") {
			ext = ""
		}
		if ext == "" {
			continue
		}
		group := extensions[ext]
		if group == nil {
			group = &extensionTotal{extension: ext}
			extensions[ext] = group
		}
		group.count++
		group.size += size
	}
	groups := make([]extensionTotal, 0, len(extensions))
	for _, group := range extensions {
		groups = append(groups, *group)
	}
	sort.Slice(groups, func(i, j int) bool {
		if groups[i].count != groups[j].count {
			return groups[i].count > groups[j].count
		}
		return groups[i].extension > groups[j].extension
	})
	sort.Strings(paths)
	var out strings.Builder
	fmt.Fprintf(&out, "Files: %d  Size: %s\n\n", len(files), formatDirectorySize(totalSize))
	if len(groups) > 0 {
		out.WriteString("Languages:\n")
		for _, group := range groups[:min(20, len(groups))] {
			fmt.Fprintf(&out, "  .%-12s %5d files  %s\n", group.extension, group.count, formatDirectorySize(group.size))
		}
		out.WriteByte('\n')
	}
	keyNames := []string{"Cargo.toml", "package.json", "go.mod", "requirements.txt", "pyproject.toml", "Makefile", "CMakeLists.txt", "Dockerfile", ".uproject", "README.md", "BUILD", "build.gradle", "pom.xml"}
	var keys []string
	for _, name := range keyNames {
		count := 0
		for _, path := range paths {
			if sqliteLike(path, "%"+name) {
				keys = append(keys, path)
				count++
				if count == 3 {
					break
				}
			}
		}
	}
	if len(keys) > 0 {
		out.WriteString("Key files:\n")
		for _, key := range keys {
			fmt.Fprintf(&out, "  %s\n", key)
		}
	}
	return out.String(), nil
}
