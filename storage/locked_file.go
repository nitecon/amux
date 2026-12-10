package storage

import (
	"fmt"
	"io"
	"math"
	"os"
)

// ReadLockedFile reads at most limit bytes from a file whose lock is held by
// the caller. Oversized data is rejected rather than silently truncated.
func ReadLockedFile(file *os.File, limit int64) ([]byte, error) {
	if limit < 0 || limit == math.MaxInt64 {
		return nil, fmt.Errorf("invalid locked file limit")
	}
	data, err := io.ReadAll(io.NewSectionReader(file, 0, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("locked file exceeds %d bytes", limit)
	}
	return data, nil
}

// WriteLockedFile replaces and syncs bytes without replacing the locked inode.
func WriteLockedFile(file *os.File, data []byte) error {
	if err := file.Truncate(0); err != nil {
		return err
	}
	if _, err := file.WriteAt(data, 0); err != nil {
		return err
	}
	return file.Sync()
}
