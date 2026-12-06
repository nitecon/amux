package storage

import (
	"fmt"
	"os"
)

// OpenAsset opens a pre-provisioned regular file for streaming reads.
func OpenAsset(path string) (*os.File, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, err
	}
	if !info.Mode().IsRegular() {
		file.Close()
		return nil, fmt.Errorf("asset is not a regular file: %s", path)
	}
	return file, nil
}
