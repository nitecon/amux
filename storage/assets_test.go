package storage

import (
	"errors"
	"fmt"
	"testing"
)

func TestOpenAssetReportsDirectoryTypeWithoutChangingMessage(t *testing.T) {
	path := t.TempDir()
	file, err := OpenAsset(path)
	if file != nil {
		file.Close()
		t.Fatal("opened directory as regular file")
	}
	var typeErr *AssetTypeError
	if !errors.As(err, &typeErr) || typeErr.Path != path || !typeErr.Mode.IsDir() {
		t.Fatalf("asset error: %#v", err)
	}
	if want := fmt.Sprintf("asset is not a regular file: %s", path); err.Error() != want {
		t.Fatalf("got %q want %q", err, want)
	}
}
