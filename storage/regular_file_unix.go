//go:build unix

package storage

import (
	"golang.org/x/sys/unix"
	"os"
)

// A substituted FIFO must not block before descriptor validation.
func openBoundedRegular(root *os.Root, name string) (*os.File, error) {
	return root.OpenFile(name, os.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW, 0)
}
