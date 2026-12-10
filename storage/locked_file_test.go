package storage

import (
	"bytes"
	"math"
	"os"
	"path/filepath"
	"testing"
)

func TestLockedFileReadWriteAndBounds(t *testing.T) {
	file, err := os.OpenFile(filepath.Join(t.TempDir(), "reservation"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := WriteLockedFile(file, []byte("intent")); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadLockedFile(file, 6); err != nil || !bytes.Equal(got, []byte("intent")) {
		t.Fatalf("read=%q err=%v", got, err)
	}
	for _, limit := range []int64{5, -1, math.MaxInt64} {
		if _, err := ReadLockedFile(file, limit); err == nil {
			t.Fatalf("limit %d accepted", limit)
		}
	}
	if err := WriteLockedFile(file, nil); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadLockedFile(file, 6); err != nil || len(got) != 0 {
		t.Fatalf("cleared read=%q err=%v", got, err)
	}
}
