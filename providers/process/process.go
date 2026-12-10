// Package process owns native stdio agent processes without a PTY.
package process

import (
	"context"
	"errors"
	"fmt"
	"go/version"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
)

type Options struct {
	Command         []string
	Directory       string
	Env             []string
	Stderr          io.Writer
	ShutdownTimeout time.Duration
}
type Process struct {
	command  *exec.Cmd
	stdout   *os.File
	stdin    *os.File
	done     chan struct{}
	once     sync.Once
	err      error
	shutdown time.Duration
	cleanup  func()
	kill     func() error
	stderr   *stderrTail
}

const stderrTailLimit = 64 << 10

// Executable resolves provider commands for clients launched with a minimal PATH.
func Executable(name string) string {
	return executable(name, executableDirectories())
}

func executable(name string, directories []string) string {
	if name == "" || filepath.Base(name) != name {
		return name
	}
	if _, err := exec.LookPath(name); err == nil {
		return name
	}
	for _, directory := range directories {
		if path, err := exec.LookPath(filepath.Join(directory, name)); err == nil {
			return path
		}
	}
	return name
}

func executableDirectories() []string {
	var directories []string
	add := func(root string, parts ...string) {
		if filepath.IsAbs(root) {
			directory := filepath.Join(append([]string{root}, parts...)...)
			if !slices.Contains(directories, directory) {
				directories = append(directories, directory)
			}
		}
	}
	home, _ := os.UserHomeDir()
	add(home, ".local", "bin")
	prefix := os.Getenv("NPM_CONFIG_PREFIX")
	if prefix == "" {
		prefix = os.Getenv("npm_config_prefix")
	}
	if runtime.GOOS == "windows" {
		add(prefix)
		add(os.Getenv("APPDATA"), "npm")
		add(os.Getenv("NVM_SYMLINK"))
		add(os.Getenv("ProgramFiles"), "nodejs")
		add(visualStudioClangDirectory())
		return directories
	}
	add(prefix, "bin")
	add(home, ".npm-global", "bin")
	if runtime.GOOS == "darwin" {
		add(os.Getenv("HOMEBREW_PREFIX"), "bin")
		add("/opt/homebrew/bin")
	}
	add("/usr/local/bin")
	nvm := os.Getenv("NVM_DIR")
	if nvm == "" && home != "" {
		nvm = filepath.Join(home, ".nvm")
	}
	if filepath.IsAbs(nvm) {
		root := filepath.Join(nvm, "versions", "node")
		entries, _ := os.ReadDir(root)
		nodeVersion := func(name string) string { return "go" + strings.TrimPrefix(name, "v") }
		slices.SortFunc(entries, func(a, b os.DirEntry) int {
			return version.Compare(nodeVersion(b.Name()), nodeVersion(a.Name()))
		})
		for _, entry := range entries {
			if entry.IsDir() && strings.HasPrefix(entry.Name(), "v") && version.IsValid(nodeVersion(entry.Name())) {
				add(root, entry.Name(), "bin")
			}
		}
	}
	return directories
}

// CommandContext resolves the same provider launchers and PATH as Start.
func CommandContext(ctx context.Context, name string, args ...string) *exec.Cmd {
	directories := executableDirectories()
	name, args = providerCommand(name, args, directories)
	command := exec.CommandContext(ctx, name, args...)
	command.Env = environment(nil, directories)
	return command
}

func providerCommand(name string, args, directories []string) (string, []string) {
	path := executable(name, directories)
	if runtime.GOOS == "windows" {
		return npmCommand(path, args, directories)
	}
	return path, args
}

func environment(env, directories []string) []string {
	if env == nil {
		env = os.Environ()
	}
	var path string
	for _, value := range env {
		key, current, ok := strings.Cut(value, "=")
		if ok && (key == "PATH" || runtime.GOOS == "windows" && strings.EqualFold(key, "PATH")) {
			path = current
		}
	}
	parts := filepath.SplitList(path)
	for _, directory := range directories {
		if !slices.Contains(parts, directory) {
			parts = append(parts, directory)
		}
	}
	return append(slices.Clone(env), "PATH="+strings.Join(parts, string(os.PathListSeparator)))
}

type stderrTail struct {
	mu   sync.Mutex
	data []byte
}

func (t *stderrTail) Write(data []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	n := len(data)
	if n >= stderrTailLimit {
		t.data = append(t.data[:0], data[n-stderrTailLimit:]...)
		return n, nil
	}
	if len(t.data)+n > stderrTailLimit {
		t.data = append(t.data[:0], t.data[len(t.data)+n-stderrTailLimit:]...)
	}
	t.data = append(t.data, data...)
	return n, nil
}

type diagnosticError struct {
	cause  error
	stderr string
}

func (e *diagnosticError) Error() string { return e.cause.Error() + "\nprovider stderr: " + e.stderr }
func (e *diagnosticError) Unwrap() error { return e.cause }

// Diagnostics attaches the bounded child stderr tail to an error when available.
func (p *Process) Diagnostics(err error) error {
	if err == nil {
		return nil
	}
	var prior *diagnosticError
	if errors.As(err, &prior) {
		return err
	}
	p.stderr.mu.Lock()
	tail := strings.TrimSpace(strings.ToValidUTF8(string(p.stderr.data), "\uFFFD"))
	p.stderr.mu.Unlock()
	if tail == "" {
		return err
	}
	return &diagnosticError{cause: err, stderr: tail}
}

// ValidateDirectory returns the absolute path to an existing working directory.
func ValidateDirectory(directory, provider string) (string, error) {
	if directory == "" {
		return "", fmt.Errorf("%s working directory is required", provider)
	}
	abs, err := filepath.Abs(directory)
	if err != nil {
		return "", fmt.Errorf("resolve %s working directory: %w", provider, err)
	}
	info, err := os.Stat(abs)
	if err != nil || !info.IsDir() {
		return "", fmt.Errorf("%s working directory must exist", provider)
	}
	return abs, nil
}

func Start(ctx context.Context, options Options) (*Process, error) {
	if len(options.Command) == 0 || options.Command[0] == "" {
		return nil, fmt.Errorf("provider command is required")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	directories := executableDirectories()
	name, args := providerCommand(options.Command[0], options.Command[1:], directories)
	command := exec.Command(name, args...)
	command.Dir = options.Directory
	command.Env = environment(options.Env, directories)
	tail := &stderrTail{}
	command.Stderr = tail
	if options.Stderr != nil {
		command.Stderr = io.MultiWriter(tail, options.Stderr)
	}
	command.WaitDelay = 250 * time.Millisecond
	configureProcess(command)
	inReader, inWriter, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	outReader, outWriter, err := os.Pipe()
	if err != nil {
		inReader.Close()
		inWriter.Close()
		return nil, err
	}
	command.Stdin = inReader
	command.Stdout = outWriter
	if err := command.Start(); err != nil {
		inReader.Close()
		inWriter.Close()
		outReader.Close()
		outWriter.Close()
		return nil, fmt.Errorf("start provider process: %w", err)
	}
	inReader.Close()
	outWriter.Close()
	cleanup, kill, err := ownProcess(command)
	if err != nil {
		command.Process.Kill()
		command.Wait()
		inWriter.Close()
		outReader.Close()
		return nil, err
	}
	timeout := options.ShutdownTimeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	p := &Process{command: command, stdin: inWriter, stdout: outReader, done: make(chan struct{}), shutdown: timeout, cleanup: cleanup, kill: kill, stderr: tail}
	// The pipe endpoints are ours, not StdoutPipe: Wait cannot close stdout before
	// the RPC reader has consumed a final buffered response from an exiting agent.
	go func() { p.err = command.Wait(); close(p.done) }()
	go func() {
		select {
		case <-ctx.Done():
			p.Close()
		case <-p.done:
		}
	}()
	return p, nil
}
func (p *Process) Read(data []byte) (int, error)  { return p.stdout.Read(data) }
func (p *Process) Write(data []byte) (int, error) { return p.stdin.Write(data) }
func (p *Process) Done() <-chan struct{}          { return p.done }
func (p *Process) Close() error {
	p.once.Do(func() {
		p.stdin.Close() // Protocol EOF gives the provider time to save its own session.
		timer := time.NewTimer(p.shutdown)
		defer timer.Stop()
		select {
		case <-p.done:
		case <-timer.C:
			p.kill()
			<-p.done
		}
		p.stdout.Close()
		p.cleanup()
	})
	return p.err
}
