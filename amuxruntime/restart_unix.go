//go:build !windows

package amuxruntime

import (
	"os"
	"syscall"
)

// restartClient replaces this process with the installed binary, keeping its
// process ID so a supervisor sees one uninterrupted service.
func restartClient(executable string) error {
	return syscall.Exec(executable, os.Args, os.Environ())
}
