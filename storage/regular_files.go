package storage

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// inspectRegularPath rejects symlink components without interpreting files.
func inspectRegularPath(root *os.Root, name string) (os.FileInfo, error) {
	if !filepath.IsLocal(name) {
		return nil, fmt.Errorf("path must be local")
	}
	for _, part := range strings.FieldsFunc(name, func(r rune) bool { return r == '/' || r == '\\' }) {
		if part == ".." {
			return nil, fmt.Errorf("parent components are not allowed")
		}
	}
	path := "."
	var info os.FileInfo
	var err error
	for _, part := range strings.Split(filepath.Clean(name), string(filepath.Separator)) {
		if part == "." {
			continue
		}
		path = filepath.Join(path, part)
		info, err = root.Lstat(path)
		if err != nil {
			return nil, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("symlinks are not allowed")
		}
	}
	if info == nil {
		return root.Stat(".")
	}
	return info, nil
}

// InspectRegularPath returns a path's type beneath an explicit root, rejecting symlinks.
func InspectRegularPath(root, name string) (os.FileMode, error) {
	r, err := os.OpenRoot(root)
	if err != nil {
		return 0, err
	}
	defer r.Close()
	info, err := inspectRegularPath(r, name)
	if err != nil {
		return 0, err
	}
	return info.Mode(), nil
}

// ListRegularDirectory lists names in one symlink-free directory beneath root.
func ListRegularDirectory(ctx context.Context, root, name string, limit int) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if limit < 1 {
		return nil, fmt.Errorf("invalid directory entry limit")
	}
	r, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	before, err := inspectRegularPath(r, name)
	if err != nil {
		return nil, err
	}
	if !before.IsDir() {
		return nil, fmt.Errorf("path is not a directory")
	}
	f, err := openBoundedRegular(r, name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(before, opened) {
		return nil, fmt.Errorf("directory changed while opening")
	}
	names := []string{}
	for {
		if err = ctx.Err(); err != nil {
			return nil, err
		}
		entries, readErr := f.ReadDir(128)
		for _, entry := range entries {
			names = append(names, entry.Name())
			if len(names) > limit {
				return nil, fmt.Errorf("directory exceeds entry limit")
			}
		}
		if readErr == io.EOF {
			after, err := f.Stat()
			if err != nil {
				return nil, err
			}
			current, err := inspectRegularPath(r, name)
			if err != nil {
				return nil, err
			}
			if !os.SameFile(opened, current) || !opened.ModTime().Equal(after.ModTime()) || !current.ModTime().Equal(after.ModTime()) {
				return nil, fmt.Errorf("directory changed while reading")
			}
			return names, nil
		}
		if readErr != nil {
			return nil, readErr
		}
	}
}

// ReadBoundedRegularFile reads one stable regular file beneath root, refusing
// symlink components and files exceeding the caller's explicit byte limit.
func ReadBoundedRegularFile(ctx context.Context, root, name string, limit int64) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if limit < 1 || limit >= int64(^uint64(0)>>1) {
		return nil, fmt.Errorf("invalid file byte limit")
	}
	r, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	before, err := inspectRegularPath(r, name)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, fmt.Errorf("path is not a regular file")
	}
	if before.Size() > limit {
		return nil, fmt.Errorf("file exceeds byte limit")
	}
	f, err := openBoundedRegular(r, name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !opened.Mode().IsRegular() || !os.SameFile(before, opened) {
		return nil, fmt.Errorf("file changed while opening")
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("file exceeds byte limit")
	}
	after, err := f.Stat()
	if err != nil {
		return nil, err
	}
	current, err := inspectRegularPath(r, name)
	if err != nil {
		return nil, err
	}
	if !os.SameFile(opened, current) || opened.Size() != after.Size() || current.Size() != after.Size() || !opened.ModTime().Equal(after.ModTime()) || !current.ModTime().Equal(after.ModTime()) || int64(len(data)) != after.Size() {
		return nil, fmt.Errorf("file changed while reading")
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	return data, nil
}
