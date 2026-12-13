package amuxruntime

import (
	"os"
	"os/exec"

	"github.com/nitecon/amux/hidewindow"
)

// restartClient starts the installed binary with the same arguments and
// output, then lets this process exit.
func restartClient(executable string) error {
	command := exec.Command(executable, os.Args[1:]...)
	command.Stdin, command.Stdout, command.Stderr = os.Stdin, os.Stdout, os.Stderr
	// A client started without a console, as the desktop does, must not open one.
	if info, err := os.Stdout.Stat(); err != nil || info.Mode()&os.ModeCharDevice == 0 {
		hidewindow.Apply(command)
	}
	if err := command.Start(); err != nil {
		return err
	}
	return command.Process.Release()
}
