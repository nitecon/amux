//go:build windows

package windows

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/nitecon/amux/update/platform"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

type Updater struct{ platform.Flat }

func (Updater) LockUpdateFile(file *os.File) error {
	return windows.LockFileEx(windows.Handle(file.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &windows.Overlapped{})
}

func (Updater) WaitForProcessExit(pid int) error {
	handle, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return nil
	}
	defer windows.CloseHandle(handle)
	result, err := windows.WaitForSingleObject(handle, 2*60*1000)
	if err != nil {
		return err
	}
	if result != uint32(windows.WAIT_OBJECT_0) {
		return fmt.Errorf("timed out waiting for process %d to exit", pid)
	}
	time.Sleep(200 * time.Millisecond)
	return nil
}

// Avoid names that trigger Windows installer elevation heuristics.
func (Updater) HelperPattern() string { return "amux-handoff-*.exe" }

func (Updater) WriteAccessAdvice() string { return "Give your user write access to that directory" }

func (Updater) PrepareHelper(command *exec.Cmd) {
	if command.SysProcAttr == nil {
		command.SysProcAttr = &syscall.SysProcAttr{}
	}
	command.SysProcAttr.CreationFlags |= windows.CREATE_NO_WINDOW
}

// RemoveIntegration removes the Start menu shortcut and the user PATH entry
// the installer added.
func (Updater) RemoveIntegration(dir string) error {
	config, err := os.UserConfigDir()
	if err != nil {
		return err
	}
	shortcut := filepath.Join(config, "Microsoft", "Windows", "Start Menu", "Programs", "amux.lnk")
	if err := os.Remove(shortcut); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	key, err := registry.OpenKey(registry.CURRENT_USER, "Environment", registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer key.Close()
	path, kind, err := key.GetStringValue("Path")
	if errors.Is(err, registry.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	kept := withoutPathEntry(path, dir)
	if kept == path {
		return nil
	}
	if kind == registry.EXPAND_SZ {
		return key.SetExpandStringValue("Path", kept)
	}
	return key.SetStringValue("Path", kept)
}

func withoutPathEntry(path, dir string) string {
	var kept []string
	for _, entry := range strings.Split(path, ";") {
		if !strings.EqualFold(strings.TrimRight(entry, `\`), strings.TrimRight(dir, `\`)) {
			kept = append(kept, entry)
		}
	}
	return strings.Join(kept, ";")
}

// RemoveExecutable moves the executable out of the installation, because
// Windows cannot delete one that is running. It stays in the temporary
// directory until that is cleaned.
func (Updater) RemoveExecutable(path string) error {
	file, err := os.CreateTemp("", "amux-uninstalled-*.exe")
	if err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(path, file.Name())
}

// Restart starts executable as a new process; the caller then exits.
func (u Updater) Restart(executable string, args []string) error {
	return u.Relaunch(executable, args)
}
