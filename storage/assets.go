package storage

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// AssetTypeError reports a non-regular asset without changing the caller's
// existing error message.
type AssetTypeError struct {
	Path string
	Mode os.FileMode
}

func (e *AssetTypeError) Error() string {
	return fmt.Sprintf("asset is not a regular file: %s", e.Path)
}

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
		return nil, &AssetTypeError{Path: path, Mode: info.Mode()}
	}
	return file, nil
}

// SaveAsset writes a file beside its destination and publishes it only after
// the caller has finished validating the content.
func SaveAsset(ctx context.Context, path string, write func(io.Writer) error) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".asset-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err := write(f); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
