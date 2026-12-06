//go:build unix

package tools

import (
	"os"

	"golang.org/x/sys/unix"
)

// Nonblocking open prevents a file replaced by a FIFO from blocking before
// the caller can verify the opened descriptor's type.
func openKnowledgeFile(path string) (*os.File, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(fd), path), nil
}
