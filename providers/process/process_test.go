package process

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nitecon/amux/testfixture"
)

func TestStartFindsUserLocalExecutableWithMinimalPath(t *testing.T) {
	home := t.TempDir()
	bin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(bin, 0700); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	name := "amux-provider-fixture"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	testfixture.CopyExecutable(t, executable, filepath.Join(bin, name))
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("PATH", t.TempDir())
	p, err := Start(t.Context(), Options{Command: []string{name, "-test.run=^TestProcessFixture$"}, Directory: t.TempDir(), Env: append(os.Environ(), "AMUX_PROCESS_FIXTURE=1", "AMUX_PROCESS_MODE=final")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	data, err := io.ReadAll(p)
	if err != nil || string(data) != "final response\n" {
		t.Fatalf("provider output = %q, %v", data, err)
	}
	explicit := filepath.Join(home, "missing", name)
	if got := Executable(explicit); got != explicit {
		t.Fatalf("explicit path changed to %q", got)
	}
	pathBin := t.TempDir()
	testfixture.CopyExecutable(t, executable, filepath.Join(pathBin, name))
	t.Setenv("PATH", pathBin)
	if got := Executable(name); got != name {
		t.Fatalf("PATH executable lost precedence: %q", got)
	}
}

func TestStartFindsPackageManagerExecutablesWithMinimalPath(t *testing.T) {
	t.Run("package-manager", func(t *testing.T) {
		home := t.TempDir()
		bin := filepath.Join(home, ".nvm", "versions", "node", "v22.10.0", "bin")
		if runtime.GOOS == "windows" {
			bin = filepath.Join(home, "npm")
		}
		testStartWithMinimalPath(t, home, bin)
	})
	if runtime.GOOS == "darwin" {
		t.Run("homebrew", func(t *testing.T) {
			home := t.TempDir()
			prefix := filepath.Join(home, "homebrew")
			t.Setenv("HOMEBREW_PREFIX", prefix)
			testStartWithMinimalPath(t, home, filepath.Join(prefix, "bin"))
		})
	}
	if runtime.GOOS == "windows" {
		t.Run("visual-studio-clang", func(t *testing.T) {
			home := t.TempDir()
			vc := filepath.Join(home, "VC")
			arch := "x64"
			if runtime.GOARCH == "arm64" {
				arch = "ARM64"
			}
			bin := filepath.Join(vc, "Tools", "Llvm", arch, "bin")
			t.Setenv("VCINSTALLDIR", vc)
			if err := os.MkdirAll(bin, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(bin, "clang.exe"), nil, 0600); err != nil {
				t.Fatal(err)
			}
			testStartWithMinimalPath(t, home, bin)
		})
	}
}

func testStartWithMinimalPath(t *testing.T, home, bin string) {
	t.Helper()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("APPDATA", home)
	t.Setenv("NVM_DIR", filepath.Join(home, ".nvm"))
	t.Setenv("NVM_SYMLINK", "")
	t.Setenv("NPM_CONFIG_PREFIX", "")
	t.Setenv("npm_config_prefix", "")
	t.Setenv("PATH", t.TempDir())
	name := "amux-provider-fixture"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if err := os.MkdirAll(bin, 0700); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(bin, name)
	testfixture.CopyExecutable(t, executable, path)
	p, err := Start(t.Context(), Options{
		Command: []string{name, "-test.run=^TestProcessFixture$"},
		Env:     append(os.Environ(), "AMUX_PROCESS_FIXTURE=1", "AMUX_PROCESS_MODE=lookup", "AMUX_PROCESS_LOOKUP="+name),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	data, err := io.ReadAll(p)
	if err != nil || strings.TrimSpace(string(data)) != path {
		t.Fatalf("child executable lookup = %q, %v; want %s", data, err, path)
	}
}

func TestWindowsNPMProviderUsesNodeEntryPoint(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("npm batch launchers are Windows-specific")
	}
	root := t.TempDir()
	t.Setenv("PATH", t.TempDir())
	t.Setenv("PATHEXT", ".EXE;.CMD")
	shim := filepath.Join(root, "codex.cmd")
	node := filepath.Join(root, "node.exe")
	pkg := filepath.Join(root, "node_modules", "@openai", "codex")
	if err := os.MkdirAll(pkg, 0700); err != nil {
		t.Fatal(err)
	}
	for path, data := range map[string]string{shim: "", node: "", filepath.Join(pkg, "package.json"): `{"bin":{"codex":"bin/codex.js"}}`} {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	command, args := providerCommand("codex", []string{"app-server"}, []string{root})
	if command != node || len(args) != 2 || args[0] != filepath.Join(pkg, "bin", "codex.js") || args[1] != "app-server" {
		t.Fatalf("provider command = %q %q", command, args)
	}
}

func TestProcessFixture(t *testing.T) {
	if os.Getenv("AMUX_PROCESS_FIXTURE") != "1" {
		return
	}
	switch os.Getenv("AMUX_PROCESS_MODE") {
	case "lookup":
		path, err := exec.LookPath(os.Getenv("AMUX_PROCESS_LOOKUP"))
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Fprintln(os.Stdout, path)
		os.Exit(0)
	case "final":
		io.WriteString(os.Stdout, "final response\n")
		os.Exit(0)
	case "eof":
		io.Copy(io.Discard, os.Stdin)
		os.WriteFile("saved", []byte("session saved"), 0600)
		os.Exit(0)
	case "hang":
		io.Copy(io.Discard, os.Stdin)
		time.Sleep(time.Hour)
	case "stderr":
		io.WriteString(os.Stderr, strings.Repeat("x", 2*stderrTailLimit)+" final diagnostic")
		os.Exit(7)
	}
	os.Exit(1)
}

func TestProcessCapturesBoundedStderrAndPreservesProvidedWriter(t *testing.T) {
	var output bytes.Buffer
	p, err := Start(t.Context(), Options{Command: []string{os.Args[0], "-test.run=^TestProcessFixture$"}, Directory: t.TempDir(), Env: append(os.Environ(), "AMUX_PROCESS_FIXTURE=1", "AMUX_PROCESS_MODE=stderr"), Stderr: &output})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Close(); err == nil {
		t.Fatal("expected failed child")
	}
	if output.Len() != 2*stderrTailLimit+len(" final diagnostic") {
		t.Fatalf("stderr writer got %d bytes", output.Len())
	}
	cause := errors.New("protocol failed")
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := p.Diagnostics(cause)
			if !errors.Is(err, cause) || !strings.HasSuffix(err.Error(), " final diagnostic") || len(err.Error()) > stderrTailLimit+100 {
				t.Errorf("diagnostic length=%d err=%v", len(err.Error()), err)
			}
		}()
	}
	wg.Wait()
	if p.Diagnostics(nil) != nil {
		t.Fatal("diagnostics added to success")
	}
}
func processFixture(t *testing.T, mode string, ctx context.Context) *Process {
	t.Helper()
	timeout := 5 * time.Second
	if mode == "hang" {
		timeout = 100 * time.Millisecond
	}
	p, err := Start(ctx, Options{Command: []string{os.Args[0], "-test.run=^TestProcessFixture$"}, Directory: t.TempDir(), Env: append(os.Environ(), "AMUX_PROCESS_FIXTURE=1", "AMUX_PROCESS_MODE="+mode), ShutdownTimeout: timeout})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	return p
}
func TestFinalOutputSurvivesProcessExit(t *testing.T) {
	p := processFixture(t, "final", context.Background())
	select {
	case <-p.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("provider did not exit")
	}
	data, err := io.ReadAll(p)
	if err != nil || string(data) != "final response\n" {
		t.Fatalf("final output lost: %q, %v", data, err)
	}
}
func TestCloseLetsProviderSaveOnEOF(t *testing.T) {
	p := processFixture(t, "eof", context.Background())
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(p.command.Dir + string(os.PathSeparator) + "saved")
	if err != nil || string(data) != "session saved" {
		t.Fatalf("provider was killed before save: %q, %v", data, err)
	}
}
func TestCancellationRetiresUnresponsiveProcess(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	p := processFixture(t, "hang", ctx)
	cancel()
	select {
	case <-p.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("provider survived owner cancellation")
	}
}
