//go:build desktop && windows

package desktop

import (
	"os/exec"

	"github.com/nitecon/amux/desktop/hidewindow"
)

func hideClientWindow(command *exec.Cmd) {
	hidewindow.Apply(command)
}
