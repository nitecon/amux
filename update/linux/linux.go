//go:build linux

package linux

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/nitecon/amux/update/platform"
)

// The installer links the command and adds the application menu entry here.
const (
	commandLink  = "/usr/local/bin/amux"
	desktopEntry = "/usr/local/share/applications/amux.desktop"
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

func (Updater) RemoveIntegration(dir string) error {
	return removeIntegration(dir, commandLink, desktopEntry)
}

// The command link goes only when it points into dir, so a link to another
// install is left alone.
func removeIntegration(dir, link, entry string) error {
	paths := []string{entry}
	if target, err := filepath.EvalSymlinks(link); err == nil && filepath.Dir(target) == dir {
		paths = append(paths, link)
	}
	for _, path := range paths {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}
