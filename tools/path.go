package tools

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// checkoutPath anchors a caller path without cleaning its components, so the
// operating system resolves symlinks and .. in their original order.
func checkoutPath(directory, path string) (string, error) {
	if filepath.IsAbs(path) {
		return path, nil
	}
	if directory == "" {
		directory = "."
	}
	if runtime.GOOS == "windows" {
		volume := filepath.VolumeName(path)
		if volume != "" || len(path) > 0 && os.IsPathSeparator(path[0]) {
			base, err := resolveFilesystemPath(directory)
			if err != nil {
				return "", err
			}
			base, err = filepath.Abs(base)
			if err != nil {
				return "", err
			}
			selectedVolume := filepath.VolumeName(base)
			if volume != "" {
				if !strings.EqualFold(volume, selectedVolume) {
					return "", fmt.Errorf("drive-relative path is outside the selected checkout drive")
				}
				path = path[len(volume):]
			}
			if len(path) > 0 && os.IsPathSeparator(path[0]) {
				return selectedVolume + path, nil
			}
			directory = base
		}
	}
	if len(directory) > 0 && os.IsPathSeparator(directory[len(directory)-1]) {
		return directory + path, nil
	}
	return directory + string(os.PathSeparator) + path, nil
}

// absoluteCheckoutPath preserves components when the selected directory is
// relative too. filepath.Abs would clean them before filesystem resolution.
func absoluteCheckoutPath(directory, path string) (string, error) {
	if filepath.IsAbs(path) {
		return path, nil
	}
	if !filepath.IsAbs(directory) {
		cwd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		directory, err = checkoutPath(cwd, directory)
		if err != nil {
			return "", err
		}
	}
	return checkoutPath(directory, path)
}

// parentPath returns the syntactic parent without removing dot components.
func parentPath(path string) string {
	dir, _ := filepath.Split(path)
	if dir == "" {
		return "."
	}
	minimum := len(filepath.VolumeName(dir)) + 1
	for len(dir) > minimum && os.IsPathSeparator(dir[len(dir)-1]) {
		dir = dir[:len(dir)-1]
	}
	return dir
}
