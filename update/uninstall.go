package update

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// updateLockName is the lock file an update leaves in the installation directory.
const updateLockName = ".amux-update.lock"

// Uninstall removes the installed release that owns executable: the files its
// update.json lists, the manifest, and what the installer added outside the
// installation directory. Settings and other files amux never listed stay.
func Uninstall(executable string) error {
	dir, app, localCLI, err := updateInstallPaths(executable)
	if err != nil {
		return err
	}
	return uninstallAt(dir, app, localCLI, native.RemoveIntegration, native.RemoveExecutable)
}

func uninstallAt(dir, app, localCLI string, removeIntegration, removeExecutable func(string) error) error {
	if app != "" {
		// A macOS app is sealed and removed as a whole.
		return os.RemoveAll(app)
	}
	build, err := readBuild(dir)
	if err != nil {
		return fmt.Errorf("%s has no usable %s, so amux cannot tell which files it installed: %w", dir, ManifestName, err)
	}
	names, err := installedNames(build, localCLI)
	if err != nil {
		return err
	}
	// Integration goes first: if it needs more rights, the install is still whole.
	if err := removeIntegration(dir); err != nil {
		if errors.Is(err, fs.ErrPermission) {
			return fmt.Errorf("amux uninstall needs administrator rights here; run it again with them: %w", err)
		}
		return err
	}
	for _, name := range append(names, updateLockName) {
		remove := os.Remove
		if name == localCLI {
			remove = removeExecutable
		}
		if err := remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	// The directory goes only when nothing else is left in it.
	if entries, err := os.ReadDir(dir); err == nil && len(entries) == 0 {
		return os.Remove(dir)
	}
	return nil
}
