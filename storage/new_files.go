package storage

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// CheckNewFiles checks destination and file collisions without creating anything.
// Paths are relative to checkout, and symlinks cannot escape it or destination.
func CheckNewFiles(ctx context.Context, checkout, directory string, files map[string][]byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	root, err := os.OpenRoot(checkout)
	if err != nil {
		return err
	}
	defer root.Close()
	_, err = checkNewFiles(ctx, root, directory, files)
	return err
}

// WriteNewFiles creates preflighted files inside a selected checkout.
// Existing files are never replaced, even if they appear after preflight.
func WriteNewFiles(ctx context.Context, checkout, directory string, files map[string][]byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	root, err := os.OpenRoot(checkout)
	if err != nil {
		return err
	}
	defer root.Close()
	names, err := checkNewFiles(ctx, root, directory, files)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := root.MkdirAll(directory, 0755); err != nil {
		return err
	}
	dest, err := root.OpenRoot(directory)
	if err != nil {
		return err
	}
	defer dest.Close()
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := dest.MkdirAll(filepath.Dir(name), 0755); err != nil {
			return err
		}
		f, err := dest.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
		if err != nil {
			return fmt.Errorf("create %s: %w", name, err)
		}
		_, writeErr := f.Write(files[name])
		closeErr := f.Close()
		if writeErr != nil {
			return writeErr
		}
		if closeErr != nil {
			return closeErr
		}
	}
	return nil
}

func checkNewFiles(ctx context.Context, root *os.Root, directory string, files map[string][]byte) ([]string, error) {
	if !filepath.IsLocal(directory) {
		return nil, fmt.Errorf("invalid destination directory %q", directory)
	}
	for _, component := range strings.FieldsFunc(directory, func(r rune) bool { return r <= 127 && os.IsPathSeparator(uint8(r)) }) {
		if component == ".." {
			return nil, fmt.Errorf("invalid destination directory %q", directory)
		}
	}
	names := make([]string, 0, len(files))
	for name := range files {
		if !filepath.IsLocal(name) || name == "." || filepath.Clean(name) != name {
			return nil, fmt.Errorf("invalid destination file %q", name)
		}
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		for parent := filepath.Dir(name); parent != "."; parent = filepath.Dir(parent) {
			if _, exists := files[parent]; exists {
				return nil, fmt.Errorf("destination path conflicts with parent file: %s", parent)
			}
		}
	}
	exists, err := checkNewDirectory(ctx, root, directory)
	if err != nil {
		return nil, err
	}
	if !exists {
		return names, nil
	}
	dest, err := root.OpenRoot(directory)
	if err != nil {
		return nil, err
	}
	defer dest.Close()
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		parentExists, err := checkNewDirectory(ctx, dest, filepath.Dir(name))
		if err != nil {
			return nil, err
		}
		if !parentExists {
			continue
		}
		if _, err := dest.Lstat(name); err == nil {
			return nil, fmt.Errorf("destination already exists: %s", name)
		} else if !os.IsNotExist(err) {
			return nil, err
		}
	}
	return names, nil
}

// checkNewDirectory verifies each existing component; dangling and escaping
// symlinks fail closed while a genuinely missing component is allowed.
func checkNewDirectory(ctx context.Context, root *os.Root, directory string) (bool, error) {
	current := "."
	for _, part := range strings.Split(filepath.Clean(directory), string(filepath.Separator)) {
		if part == "." {
			continue
		}
		if err := ctx.Err(); err != nil {
			return false, err
		}
		current = filepath.Join(current, part)
		_, err := root.Lstat(current)
		if os.IsNotExist(err) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		info, err := root.Stat(current)
		if err != nil {
			return false, err
		}
		if !info.IsDir() {
			return false, fmt.Errorf("destination parent is not a directory: %s", current)
		}
	}
	return true, nil
}
