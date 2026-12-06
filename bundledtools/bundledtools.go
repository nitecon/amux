// Package bundledtools resolves and runs binaries shipped beside amux.
package bundledtools

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

const (
	MemoryNoUpdate = "AGENT_MEMORY_NO_UPDATE=1"
	ToolsNoUpdate  = "AGENT_TOOLS_NO_UPDATE=1"
)

// Path resolves a shipped binary from the explicit override or beside amux.
func Path(executable, overrideDirectory, binary string) (string, bool) {
	directory := overrideDirectory
	if directory == "" {
		if executable == "" {
			var err error
			executable, err = os.Executable()
			if err != nil {
				return "", false
			}
		}
		directory = filepath.Dir(executable)
	}
	path, err := filepath.Abs(filepath.Join(directory, FileName(binary)))
	if err != nil {
		return "", false
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	return path, true
}

// FileName returns the platform filename of a bundled executable.
func FileName(binary string) string {
	if runtime.GOOS == "windows" && !strings.EqualFold(filepath.Ext(binary), ".exe") {
		return binary + ".exe"
	}
	return binary
}

// Environment preserves the caller's environment while disabling bundled self-updaters.
func Environment() []string {
	environment := make([]string, 0, len(os.Environ())+2)
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if name == "AGENT_MEMORY_NO_UPDATE" || name == "AGENT_TOOLS_NO_UPDATE" {
			continue
		}
		environment = append(environment, entry)
	}
	return append(environment, MemoryNoUpdate, ToolsNoUpdate)
}

// ConfigureProcess applies platform-specific settings to a bundled child.
func ConfigureProcess(command *exec.Cmd) { configureProcess(command) }
