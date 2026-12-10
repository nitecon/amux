package process

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/nitecon/amux/hidewindow"
)

func visualStudioClangDirectory() string {
	vc := os.Getenv("VCINSTALLDIR")
	if vc == "" {
		vc = installedVisualStudioVC()
	}
	if !filepath.IsAbs(vc) {
		return ""
	}
	arch := "x64"
	if runtime.GOARCH == "arm64" {
		arch = "ARM64"
	}
	dir := filepath.Join(vc, "Tools", "Llvm", arch, "bin")
	if _, err := os.Stat(filepath.Join(dir, "clang.exe")); err == nil {
		return dir
	}
	return ""
}

var installedVisualStudioVC = sync.OnceValue(func() string {
	programFiles := os.Getenv("ProgramFiles(x86)")
	if !filepath.IsAbs(programFiles) {
		return ""
	}
	locator := filepath.Join(programFiles, "Microsoft Visual Studio", "Installer", "vswhere.exe")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, locator, "-latest", "-products", "*", "-requires", "Microsoft.VisualStudio.Component.VC.Llvm.Clang", "-property", "installationPath")
	hidewindow.Apply(command)
	output, err := command.Output()
	if err != nil {
		return ""
	}
	install := strings.TrimSpace(string(output))
	if !filepath.IsAbs(install) {
		return ""
	}
	return filepath.Join(install, "VC")
})
