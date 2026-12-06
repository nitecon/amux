//go:build !windows

package tools

import "path/filepath"

func resolveFilesystemPath(path string) (string, error) {
	return filepath.EvalSymlinks(path)
}
