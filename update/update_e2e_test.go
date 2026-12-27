//go:build !windows

package update

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestStagedFlatUpdateRunsHelperAndRestartsDesktop(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the fixture uses a flat Linux release")
	}
	_, cliName, _, err := target()
	if err != nil {
		t.Skip(err)
	}
	root := t.TempDir()
	cacheRoot := filepath.Join(root, "cache")
	if err := os.MkdirAll(cacheRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	installDir := filepath.Join(root, "install")
	if err := os.MkdirAll(installDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cli := filepath.Join(installDir, cliName)
	projectRoot := projectRoot(t)
	cliBuild := exec.Command("go", "build", "-trimpath", "-o", cli, "./cmd")
	cliBuild.Dir = projectRoot
	if output, err := cliBuild.CombinedOutput(); err != nil {
		t.Fatalf("build CLI helper: %v\n%s", err, output)
	}
	if err := os.Chmod(cli, 0o755); err != nil {
		t.Fatal(err)
	}
	models := []byte("{\"version\":1,\"models\":[]}\n")
	license := []byte("license\n")
	writeFile(t, filepath.Join(installDir, "models.json"), models, 0o600)
	writeFile(t, filepath.Join(installDir, "LICENSE"), license, 0o600)
	// The installed release also shipped a helper that the new release drops.
	stale := filepath.Join(installDir, "legacy-helper")
	writeFile(t, stale, []byte("helper\n"), 0o755)
	kept := filepath.Join(installDir, "user-file.txt")
	writeFile(t, kept, []byte("keep\n"), 0o600)
	writeJSON(t, filepath.Join(installDir, ManifestName), Build{
		Revision: strings.Repeat("a", 40), Version: "1.0.0", Tag: "v1.0.0", Target: targetTriple(),
		GoOS: runtime.GOOS, GoArch: runtime.GOARCH,
		Files: []File{
			{Path: cliName, SHA256: mustHash(t, cli), Executable: true},
			{Path: "models.json", SHA256: hashBytes(models)}, {Path: "LICENSE", SHA256: hashBytes(license)},
			{Path: "legacy-helper", SHA256: mustHash(t, stale), Executable: true},
		},
	})

	marker := filepath.Join(root, "restarted")
	newFiles := map[string][]byte{
		cliName:       []byte("#!/bin/sh\nprintf '%s' \"$*\" > \"$AMUX_RESTART_MARKER\"\n"),
		"models.json": models, "LICENSE": license,
	}
	build := Build{
		Revision: strings.Repeat("b", 40), Version: "1.0.1", Tag: "v1.0.1", Target: targetTriple(),
		GoOS: runtime.GOOS, GoArch: runtime.GOARCH,
		Files: []File{
			{Path: cliName, SHA256: hashBytes(newFiles[cliName]), Executable: true},
			{Path: "models.json", SHA256: hashBytes(models)}, {Path: "LICENSE", SHA256: hashBytes(license)},
		},
	}
	buildData, _ := json.Marshal(build)
	newFiles[ManifestName] = append(buildData, '\n')
	archive := makeBundleArchive(t, newFiles)
	stageDir := filepath.Join(cacheRoot, "amux", "updates", build.Tag)
	if err := os.MkdirAll(stageDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stageDir, 0o700); err != nil {
		t.Fatal(err)
	}
	archivePath := filepath.Join(stageDir, "bundle.tar.gz")
	writeFile(t, archivePath, archive, 0o600)
	metadata, _ := json.Marshal(stageMetadata{Tag: build.Tag, Digest: hashBytes(archive)})
	writeFile(t, filepath.Join(stageDir, "verified.json"), append(metadata, '\n'), 0o600)

	t.Setenv("AMUX_RESTART_MARKER", marker)
	if err := startApplyAt(cli, archivePath, cacheRoot, nil, []string{"--smoke", "candidate"}, 0); err != nil {
		t.Fatalf("start update helper: %v", err)
	}
	deadline := time.Now().Add(12 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(marker); err != nil {
			if log, logErr := os.ReadFile(filepath.Join(stageDir, "install.log")); logErr == nil && strings.TrimSpace(string(log)) != "update completed" {
				t.Fatalf("update helper failed: %s", log)
			}
			time.Sleep(50 * time.Millisecond)
			continue
		}
		installed, err := readInstalled(installDir)
		if err == nil && installed.Revision == build.Revision {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if _, err := os.Stat(marker); err != nil {
		log, _ := os.ReadFile(filepath.Join(stageDir, "install.log"))
		t.Fatalf("timed out waiting for staged update and restart; helper log: %s", log)
	}
	if got, err := os.ReadFile(marker); err != nil || string(got) != "--smoke candidate" {
		t.Fatalf("restarted desktop marker = %q, err=%v", got, err)
	}
	if err := verifyInstalled(installDir, build, cliName); err != nil {
		t.Fatalf("updated bundle failed verification: %v", err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("file dropped from the manifest was left installed: %v", err)
	}
	if _, err := os.Stat(kept); err != nil {
		t.Fatalf("file the manifest never listed was removed: %v", err)
	}
}

func TestRestartLaunchSupportsNoDesktopArguments(t *testing.T) {
	_, cliName, _, err := target()
	if err != nil {
		t.Skip(err)
	}
	dir := t.TempDir()
	marker := filepath.Join(dir, "restarted")
	t.Setenv("AMUX_RESTART_MARKER", marker)
	desktop := writeExecutable(t, dir, cliName, "#!/bin/sh\n: > \"$AMUX_RESTART_MARKER\"\n")
	if err := RelaunchDesktop(desktop, []string{}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(marker); err == nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("desktop was not relaunched with an empty argument list")
}

func projectRoot(t *testing.T) string {
	t.Helper()
	_, source, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("locate test source")
	}
	return filepath.Dir(filepath.Dir(source))
}

func targetTriple() string {
	switch runtime.GOOS + "/" + runtime.GOARCH {
	case "linux/amd64":
		return "x86_64-unknown-linux-gnu"
	case "darwin/arm64":
		return "aarch64-apple-darwin"
	default:
		return "x86_64-pc-windows-msvc"
	}
}

func writeExecutable(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	writeFile(t, path, []byte(content), 0o755)
	return path
}

func writeFile(t *testing.T, path string, content []byte, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, content, mode); err != nil {
		t.Fatal(err)
	}
}

func writeJSON(t *testing.T, path string, value any) {
	t.Helper()
	content, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, path, append(content, '\n'), 0o600)
}

func mustHash(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return hashBytes(data)
}

func makeBundleArchive(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var output bytes.Buffer
	compressor := gzip.NewWriter(&output)
	archive := tar.NewWriter(compressor)
	for name, content := range files {
		mode := int64(0o600)
		if strings.HasPrefix(name, "amux") {
			mode = 0o755
		}
		if err := archive.WriteHeader(&tar.Header{Name: name, Mode: mode, Size: int64(len(content)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := archive.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	if err := compressor.Close(); err != nil {
		t.Fatal(err)
	}
	return output.Bytes()
}
