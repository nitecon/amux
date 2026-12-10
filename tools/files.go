package tools

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
)

// Filesystem mutation behavior is translated from nitecon/agent-tools v2.0.0
// (Apache-2.0), crates/agent-fs/src/ops.rs:
// https://github.com/nitecon/agent-tools/blob/v2.0.0/crates/agent-fs/src/ops.rs
// See https://github.com/nitecon/agent-tools/blob/v2.0.0/LICENSE.

// Copy copies a file or recursively merges a directory into dst. Relative
// paths are resolved against directory; absolute paths retain their meaning.
func Copy(ctx context.Context, directory, src, dst string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validateMutationPaths(src, dst); err != nil {
		return err
	}
	source, err := checkoutPath(directory, src)
	if err != nil {
		return err
	}
	destination, err := checkoutPath(directory, dst)
	if err != nil {
		return err
	}
	info, err := os.Stat(source)
	if err == nil && info.IsDir() {
		if err := rejectCopyIntoSource(source, destination); err != nil {
			return err
		}
		return copyDirectory(ctx, source, destination, src, dst, nil)
	}
	return copyFile(ctx, source, destination, src, dst)
}

// Move moves a file or directory, falling back to copy followed by remove if
// rename fails, matching the pinned command's cross-filesystem behavior.
func Move(ctx context.Context, directory, src, dst string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validateMutationPaths(src, dst); err != nil {
		return err
	}
	source, err := checkoutPath(directory, src)
	if err != nil {
		return err
	}
	destination, err := checkoutPath(directory, dst)
	if err != nil {
		return err
	}
	// Go rejects renaming a directory to the identical spelling even though
	// the underlying rename succeeds. Do not normalize either path here.
	if source == destination {
		if _, err := os.Lstat(source); err == nil {
			return nil
		}
	}
	if info, err := os.Stat(source); err == nil && info.IsDir() {
		if err := rejectCopyIntoSource(source, destination); err != nil {
			// Rename of a directory to itself is a successful no-op.
			if destinationInfo, statErr := os.Stat(destination); statErr != nil || !os.SameFile(info, destinationInfo) {
				return err
			}
		}
	}
	if err := makeParentDirectories(destination); err != nil {
		return mutationError("Failed to create parent dirs for "+dst, err)
	}
	if err := os.Rename(source, destination); err == nil {
		return nil
	}
	if err := Copy(ctx, directory, src, dst); err != nil {
		return err
	}
	return Remove(ctx, directory, src)
}

// Mkdir creates path and any missing parents. An existing directory is
// accepted, matching create_dir_all; an existing non-directory fails.
func Mkdir(ctx context.Context, directory, path string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validateMutationPaths(path); err != nil {
		return err
	}
	target, err := checkoutPath(directory, path)
	if err != nil {
		return err
	}
	if err := mkdirAllLikeRust(target); err != nil {
		return mutationError("Failed to create directory "+path, err)
	}
	return nil
}

// Remove removes a file or recursively removes a directory. It removes a
// symlink itself even when that symlink points to a directory.
func Remove(ctx context.Context, directory, path string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validateMutationPaths(path); err != nil {
		return err
	}
	target, err := checkoutPath(directory, path)
	if err != nil {
		return err
	}
	info, err := os.Stat(target)
	if err == nil && info.IsDir() {
		if err := os.RemoveAll(target); err != nil {
			return mutationError("Failed to remove directory "+path, err)
		}
		return nil
	}
	if err := os.Remove(target); err != nil {
		return mutationError("Failed to remove file "+path, err)
	}
	return nil
}

func validateMutationPaths(paths ...string) error {
	for _, path := range paths {
		if path == "" {
			return fmt.Errorf("file operation paths must not be empty")
		}
	}
	return nil
}

func copyDirectory(ctx context.Context, src, dst, srcDisplay, dstDisplay string, ancestors []os.FileInfo) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := rejectCopyIntoSource(src, dst); err != nil {
		return err
	}
	info, err := os.Stat(src)
	if err != nil {
		return mutationError("Failed to read directory "+srcDisplay, err)
	}
	for _, ancestor := range ancestors {
		if os.SameFile(ancestor, info) {
			return fmt.Errorf("cannot copy directory %s: symlink cycle", srcDisplay)
		}
	}
	ancestors = append(ancestors, info)
	if err := mkdirAllLikeRust(dst); err != nil {
		return mutationError("Failed to create directory "+dstDisplay, err)
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return mutationError("Failed to read directory "+srcDisplay, err)
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		sourcePath, err := checkoutPath(src, entry.Name())
		if err != nil {
			return err
		}
		destinationPath, err := checkoutPath(dst, entry.Name())
		if err != nil {
			return err
		}
		sourceDisplay := filepath.Join(srcDisplay, entry.Name())
		destinationDisplay := filepath.Join(dstDisplay, entry.Name())
		info, err := os.Stat(sourcePath)
		if err == nil && info.IsDir() {
			if err := copyDirectory(ctx, sourcePath, destinationPath, sourceDisplay, destinationDisplay, ancestors); err != nil {
				return err
			}
		} else if err := copyFile(ctx, sourcePath, destinationPath, sourceDisplay, destinationDisplay); err != nil {
			return err
		}
	}
	return nil
}

func copyFile(ctx context.Context, src, dst, srcDisplay, dstDisplay string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := makeParentDirectories(dst); err != nil {
		return mutationError("Failed to create parent dirs for "+dstDisplay, err)
	}
	in, err := os.Open(src)
	if err != nil {
		return mutationError(fmt.Sprintf("Failed to copy %s to %s", srcDisplay, dstDisplay), err)
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return mutationError(fmt.Sprintf("Failed to copy %s to %s", srcDisplay, dstDisplay), err)
	}
	// Check the opened destination before truncating it. A path check followed
	// by O_TRUNC could destroy the source if the destination changed to an alias.
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY, info.Mode().Perm())
	if err != nil {
		return mutationError(fmt.Sprintf("Failed to copy %s to %s", srcDisplay, dstDisplay), err)
	}
	destinationInfo, err := out.Stat()
	if err != nil {
		out.Close()
		return mutationError(fmt.Sprintf("Failed to copy %s to %s", srcDisplay, dstDisplay), err)
	}
	if os.SameFile(info, destinationInfo) {
		out.Close()
		return fmt.Errorf("cannot copy %s onto the same file %s", srcDisplay, dstDisplay)
	}
	copyErr := out.Truncate(0)
	if copyErr == nil {
		_, copyErr = copyWithContext(ctx, out, in)
	}
	if copyErr == nil {
		copyErr = out.Chmod(info.Mode().Perm())
	}
	closeErr := out.Close()
	if copyErr != nil {
		if errors.Is(copyErr, context.Canceled) || errors.Is(copyErr, context.DeadlineExceeded) {
			return copyErr
		}
		return mutationError(fmt.Sprintf("Failed to copy %s to %s", srcDisplay, dstDisplay), copyErr)
	}
	if closeErr != nil {
		return mutationError(fmt.Sprintf("Failed to copy %s to %s", srcDisplay, dstDisplay), closeErr)
	}
	return nil
}

// rejectCopyIntoSource resolves existing symlink ancestors, including those of
// a destination that does not exist yet, before any destination is created.
func rejectCopyIntoSource(src, dst string) error {
	source, err := resolveFilesystemPath(src)
	if err != nil {
		return err
	}
	source, err = filepath.Abs(source)
	if err != nil {
		return err
	}
	destination, err := resolveExistingAncestors(dst)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(source, destination)
	if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("cannot copy a directory into itself")
	}
	return nil
}

func resolveExistingAncestors(path string) (string, error) {
	if !filepath.IsAbs(path) {
		cwd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		path, err = checkoutPath(cwd, path)
		if err != nil {
			return "", err
		}
	}
	var suffix []string
	for {
		resolved, err := resolveFilesystemPath(path)
		if err == nil {
			// Missing directories may be created before a later .. reaches an
			// existing symlink. Resume symlink resolution once that happens.
			missing := 0
			for i := len(suffix) - 1; i >= 0; i-- {
				part := suffix[i]
				if part == "." {
					continue
				}
				resolved = filepath.Join(resolved, part)
				if part == ".." && missing > 0 {
					missing--
					continue
				}
				if missing > 0 {
					missing++
					continue
				}
				if part == ".." {
					continue
				}
				next, lookupErr := resolveFilesystemPath(resolved)
				if lookupErr == nil {
					resolved = next
				} else if os.IsNotExist(lookupErr) {
					missing = 1
				} else {
					return "", lookupErr
				}
			}
			return resolved, nil
		}
		if !os.IsNotExist(err) {
			return "", err
		}
		minimum := len(filepath.VolumeName(path)) + 1
		for len(path) > minimum && os.IsPathSeparator(path[len(path)-1]) {
			path = path[:len(path)-1]
		}
		parent := parentPath(path)
		if parent == path {
			return "", err
		}
		_, part := filepath.Split(path)
		suffix = append(suffix, part)
		path = parent
	}
}

func copyWithContext(ctx context.Context, dst io.Writer, src io.Reader) (int64, error) {
	buffer := make([]byte, 32*1024)
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		count, readErr := src.Read(buffer)
		if count > 0 {
			written, writeErr := dst.Write(buffer[:count])
			total += int64(written)
			if writeErr != nil {
				return total, writeErr
			}
			if written != count {
				return total, io.ErrShortWrite
			}
		}
		if readErr == io.EOF {
			return total, nil
		}
		if readErr != nil {
			return total, readErr
		}
	}
}

func makeParentDirectories(path string) error {
	parent := parentPath(path)
	if parent == "" {
		return nil
	}
	return os.MkdirAll(parent, 0o777)
}

func mkdirAllLikeRust(path string) error {
	if info, err := os.Stat(path); err == nil && !info.IsDir() {
		return syscall.EEXIST
	}
	return os.MkdirAll(path, 0o777)
}

func mutationError(message string, err error) error {
	var errno syscall.Errno
	if errors.As(err, &errno) {
		// Go uses synthetic POSIX errno values for these Windows checks;
		// report the native errors produced by the reference filesystem calls.
		if runtime.GOOS == "windows" {
			switch errno {
			case syscall.EISDIR:
				errno = syscall.Errno(5) // ERROR_ACCESS_DENIED
			case syscall.EEXIST:
				errno = syscall.Errno(183) // ERROR_ALREADY_EXISTS
			}
		}
		cause := errno.Error()
		if cause != "" {
			cause = strings.ToUpper(cause[:1]) + cause[1:]
		}
		return fmt.Errorf("Error: %s\n\nCaused by:\n    %s (os error %d)\n", message, cause, errno)
	}
	return fmt.Errorf("Error: %s\n\nCaused by:\n    %v\n", message, err)
}
