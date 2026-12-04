//go:build !linux && !darwin && !windows

package project

import (
	"fmt"
	"os"
)

// TryReservationLock takes an exclusive non-blocking lock until the file is closed.
func TryReservationLock(file *os.File) error {
	return fmt.Errorf("clone locking is unsupported on this OS")
}
