//go:build linux

package linux

import (
	"path/filepath"

	"github.com/nitecon/amux/update/platform"
)

type Updater struct {
	platform.Flat
	platform.UnixProcess
}

func (Updater) LocalName(executable, cli string) string {
	if filepath.Base(executable) == cli+".bin" {
		return cli + ".bin"
	}
	return cli
}
