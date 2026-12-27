package update

import (
	"os"
	"os/exec"
)

type updaterPlatform interface {
	LockUpdateFile(*os.File) error
	WaitForProcessExit(int) error
	LocalName(executable, cli string) string
	HelperPattern() string
	PrepareHelper(*exec.Cmd)
	WriteAccessAdvice() string
	Relaunch(executable string, args []string) error
	// Restart runs executable with args in place of this process where it can.
	Restart(executable string, args []string) error
	// RemoveIntegration removes what the installer added outside dir.
	RemoveIntegration(dir string) error
	// RemoveExecutable removes the executable, which may be the running one.
	RemoveExecutable(path string) error
}

// Bundle operations are needed only on platforms that install an app bundle.
type bundleUpdater interface {
	AppBundle(binaryDir string) string
	ArchiveBinaryDir(root string) string
	MetadataDir(app string) string
	CheckInstall(dir string) error
	CheckDestination(dir, app string) error
	VerifyApp(app string) error
	InstallBundle(dir, app, stage string) error
}

func appBundle(dir string) string {
	if bundle, ok := native.(bundleUpdater); ok {
		return bundle.AppBundle(dir)
	}
	return ""
}

func checkInstallRestrictions(dir string) error {
	if bundle, ok := native.(bundleUpdater); ok {
		return bundle.CheckInstall(dir)
	}
	return nil
}
