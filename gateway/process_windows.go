//go:build windows

package gateway

import (
	"os/exec"

	"github.com/nitecon/amux/desktop/hidewindow"
)

func prepareProcess(command *exec.Cmd) {
	hidewindow.Apply(command)
}
