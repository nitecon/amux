package process

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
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

func TestProcessFixture(t *testing.T) {
	if os.Getenv("AMUX_PROCESS_FIXTURE") != "1" {
		return
	}
	switch os.Getenv("AMUX_PROCESS_MODE") {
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

func TestDiagnosticsRemovesTerminalStyle(t *testing.T) {
	tests := []struct {
		name   string
		stderr string
		want   string
	}{
		{name: "colour codes", stderr: "\x1b[2m2026-12-28\x1b[0m \x1b[31mERROR\x1b[0m failed", want: "2026-12-28 ERROR failed"},
		{name: "plain text", stderr: "no conversation found", want: "no conversation found"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := &Process{stderr: &stderrTail{data: []byte(tt.stderr)}}
			got := p.Diagnostics(errors.New("start failed")).Error()
			if want := "start failed\nprovider stderr: " + tt.want; got != want {
				t.Errorf("Diagnostics(%q)\n Recv: %#v\n Want %#v", tt.stderr, got, want)
			}
		})
	}
}
