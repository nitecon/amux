//go:build linux || darwin

package project

import (
	"os"
	"syscall"
)

// TryReservationLock takes an exclusive non-blocking lock until the file is closed.
func TryReservationLock(file *os.File) error {
	return syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
}
