package tools

import (
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// Resolve through a Windows handle rather than filepath.EvalSymlinks' manual
// component walk. Win32 normalizes non-verbatim paths before following links,
// so a manual walk can select a different target for symlink/.. operands.
func resolveFilesystemPath(path string) (string, error) {
	if !strings.HasPrefix(path, `\\?\`) && !strings.HasPrefix(path, `\\.\`) {
		absolute, err := filepath.Abs(path)
		if err != nil {
			return "", err
		}
		if strings.HasPrefix(absolute, `\\`) {
			path = `\\?\UNC\` + strings.TrimPrefix(absolute, `\\`)
		} else {
			path = `\\?\` + absolute
		}
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", err
	}
	handle, err := windows.CreateFile(name, 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(handle)
	buffer := make([]uint16, 256)
	for {
		length, err := windows.GetFinalPathNameByHandle(handle, &buffer[0], uint32(len(buffer)), 0)
		if err != nil {
			return "", err
		}
		if length >= uint32(len(buffer)) {
			buffer = make([]uint16, int(length)+1)
			continue
		}
		return ordinaryFilesystemPath(windows.UTF16ToString(buffer[:length])), nil
	}
}

func ordinaryFilesystemPath(path string) string {
	if strings.HasPrefix(path, `\\?\UNC\`) {
		return `\\` + strings.TrimPrefix(path, `\\?\UNC\`)
	}
	ordinary := strings.TrimPrefix(path, `\\?\`)
	if volume := filepath.VolumeName(ordinary); len(volume) == 2 && volume[1] == ':' && filepath.IsAbs(ordinary) {
		return ordinary
	}
	// Volume GUIDs and other namespaces need their prefix to stay absolute.
	return path
}
