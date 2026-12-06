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
					base, err = driveRelativeBase(volume, os.Environ())
					if err != nil {
						return "", err
					}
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

// driveRelativeBase uses the environment inherited by a helper process, not
// the caller's current drive, which may have a different current directory.
func driveRelativeBase(volume string, environment []string) (string, error) {
	if len(volume) != 2 || volume[1] != ':' || !('A' <= volume[0] && volume[0] <= 'Z' || 'a' <= volume[0] && volume[0] <= 'z') {
		return "", fmt.Errorf("invalid drive-relative path volume")
	}
	key := "=" + volume
	var value string
	found := false
	for _, entry := range environment {
		if len(entry) < len(key) || !strings.EqualFold(entry[:len(key)], key) {
			continue
		}
		if len(entry) == len(key) || entry[len(key)] != '=' {
			return "", fmt.Errorf("invalid current directory for drive %s", volume)
		}
		value, found = entry[len(key)+1:], true
	}
	if !found {
		return volume + `\`, nil
	}
	if !filepath.IsAbs(value) || !strings.EqualFold(filepath.VolumeName(value), volume) {
		return "", fmt.Errorf("invalid current directory for drive %s", volume)
	}
	return value, nil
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
