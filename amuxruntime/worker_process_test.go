package amuxruntime

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/google/uuid"
	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/conversation"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker"
)

type synchronizedBuffer struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (b *synchronizedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.Write(p)
}

func (b *synchronizedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.String()
}

type workerProcess struct {
	cmd            *exec.Cmd
	runID          string
	conversationID string
	poolID         string
	stderr         *synchronizedBuffer
	stdoutDone     <-chan error
}

// workerProcessSpec configures a worker subprocess through package APIs.
// A run starts from RunID or Project/Task; a pool from PoolID or Project.
type workerProcessSpec struct {
	Server, EnrolledProfile          string
	RunID, PoolID                    string
	Project, Task, Directory, Prompt string
	Provider, APIKeyEnv              string
	Command                          []string
	Goal                             *string
	TaskTools                        bool
}

func TestWorkerProcessHelper(t *testing.T) {
	if os.Getenv("AMUX_GO_WORKER_PROCESS_TEST") != "1" {
		return
	}
	var spec workerProcessSpec
	if err := json.Unmarshal([]byte(os.Getenv("AMUX_GO_WORKER_PROCESS_SPEC")), &spec); err != nil {
		t.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := runWorkerProcessSpec(ctx, os.Getenv("AMUX_GO_WORKER_PROCESS_STATE"), os.Getenv("AMUX_GO_WORKER_PROCESS_MODE"), spec); err != nil && ctx.Err() == nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

func runWorkerProcessSpec(ctx context.Context, state, mode string, spec workerProcessSpec) error {
	local, err := storage.Open(ctx, state)
	if err != nil {
		return err
	}
	defer local.Close()
	if spec.Provider == "" {
		spec.Provider = "antigravity"
	}
	if spec.APIKeyEnv == "" {
		spec.APIKeyEnv = "GATEWAY_API_KEY"
	}
	server := spec.Server
	if spec.RunID != "" {
		saved, err := local.WorkerRun(ctx, spec.RunID)
		if err != nil {
			return err
		}
		server = saved.Server
	} else if spec.PoolID != "" {
		saved, err := local.WorkerPool(ctx, spec.PoolID)
		if err != nil {
			return err
		}
		server = saved.Server
	}
	client, _, err := gatewayclient.NewForProfile(server, spec.EnrolledProfile, os.Getenv(spec.APIKeyEnv))
	if err != nil {
		return err
	}
	var open worker.Open
	if spec.TaskTools {
		executable, err := os.Executable()
		if err != nil {
			return err
		}
		open = worker.OpenWithNativeTools(worker.NativeToolsConfig{Executable: executable, Server: client.Endpoint(), APIKeyEnv: spec.APIKeyEnv, EnrolledProfile: spec.EnrolledProfile})
	}
	if mode == "pool" {
		poolID := spec.PoolID
		if poolID == "" {
			pool, err := local.CreateWorkerPool(ctx, storage.WorkerPool{ID: uuid.NewString(), Server: client.Endpoint(), Project: spec.Project, Directory: spec.Directory, Provider: spec.Provider, OS: workerTestOS(), Command: spec.Command, SlotCount: 1, Goal: spec.Goal})
			if err != nil {
				return err
			}
			poolID = pool.ID
		}
		if _, err := fmt.Println("worker pool", poolID); err != nil {
			return err
		}
		return worker.RunPool(ctx, worker.PoolConfig{Store: local, Client: client, PoolID: poolID, Open: open})
	}
	var saved *storage.WorkerRun
	if spec.RunID != "" {
		if saved, err = local.WorkerRun(ctx, spec.RunID); err != nil {
			return err
		}
	} else if saved, _, err = worker.PrepareRun(ctx, local, client, spec.Project, spec.Task, spec.Directory, spec.Provider, spec.Command, spec.Goal); err != nil {
		return err
	}
	if _, err := fmt.Println("worker run", saved.ID, "conversation", saved.ConversationID); err != nil {
		return err
	}
	if spec.Prompt != "" {
		if err := client.Enqueue(ctx, saved.Project, saved.ConversationID, uuid.NewString(), conversation.Command{Kind: "prompt", Text: spec.Prompt}); err != nil {
			return err
		}
	}
	return worker.Run(ctx, worker.Config{Store: local, Client: client, RunID: saved.ID, Open: open, AdvertisePresence: true,
		Maintenance: WorktreeMaintenance(local, client)})
}

func workerTestOS() string {
	if runtime.GOOS == "darwin" {
		return "macos"
	}
	return runtime.GOOS
}

func startWorkerProcess(t *testing.T, ctx context.Context, state string, env map[string]string, spec workerProcessSpec) *workerProcess {
	return startWorkerProcessMode(t, ctx, state, env, "run", spec)
}

func startWorkerProcessMode(t *testing.T, ctx context.Context, state string, env map[string]string, mode string, spec workerProcessSpec) *workerProcess {
	t.Helper()
	if _, explicitHome := env["HOME"]; !explicitHome && (spec.EnrolledProfile != "" || spec.Server != "") {
		home := mcpTestHome(t, config.Client{GatewayEndpoint: spec.Server, EnrolledProfile: spec.EnrolledProfile})
		env = mergeWorkerTestHome(env, home)
	}
	encoded, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestWorkerProcessHelper$")
	cmd.Env = append(workerTestEnvironment(t, env), "AMUX_GO_WORKER_PROCESS_SPEC="+string(encoded),
		"AMUX_GO_WORKER_PROCESS_STATE="+state, "AMUX_GO_WORKER_PROCESS_MODE="+mode)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr := &synchronizedBuffer{}
	cmd.Stderr = stderr
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	firstLine := make(chan string, 1)
	go func() {
		scanner := bufio.NewScanner(stdout)
		if scanner.Scan() {
			firstLine <- scanner.Text()
		} else {
			firstLine <- ""
		}
		for scanner.Scan() {
		}
		done <- scanner.Err()
	}()
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}
	})
	var line string
	select {
	case line = <-firstLine:
	case <-ctx.Done():
		t.Fatalf("worker did not report its durable run: %s", stderr)
	}
	fields := strings.Fields(line)
	if mode == "pool" {
		if len(fields) != 3 || fields[0] != "worker" || fields[1] != "pool" {
			t.Fatalf("pool startup output %q: %s", line, stderr)
		}
		return &workerProcess{cmd: cmd, poolID: fields[2], stderr: stderr, stdoutDone: done}
	}
	if len(fields) != 5 || fields[0] != "worker" || fields[1] != "run" || fields[3] != "conversation" {
		t.Fatalf("worker startup output %q: %s", line, stderr)
	}
	return &workerProcess{cmd: cmd, runID: fields[2], conversationID: fields[4], stderr: stderr, stdoutDone: done}
}

func mergeWorkerTestHome(env map[string]string, home string) map[string]string {
	copy := make(map[string]string, len(env)+2)
	for key, value := range env {
		copy[key] = value
	}
	copy["HOME"], copy["USERPROFILE"] = home, home
	return copy
}

func stopWorkerProcess(t *testing.T, ctx context.Context, process *workerProcess) {
	t.Helper()
	if err := process.cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatalf("signal worker shutdown: %v; stderr: %s", err, process.stderr)
	}
	select {
	case err := <-process.stdoutDone:
		if err != nil {
			t.Fatalf("read worker stdout: %v; stderr: %s", err, process.stderr)
		}
	case <-ctx.Done():
		t.Fatalf("worker stdout did not close: %s", process.stderr)
	}
	if err := process.cmd.Wait(); err != nil {
		t.Fatalf("worker shutdown: %v; stderr: %s", err, process.stderr)
	}
}

func workerTestEnvironment(t *testing.T, overrides map[string]string) []string {
	t.Helper()
	values := map[string]string{
		"AMUX_GO_WORKER_PROCESS_TEST": "1",
		"DISPLAY":                     "",
		"WAYLAND_DISPLAY":             "",
		"DBUS_SESSION_BUS_ADDRESS":    "",
		"HOME":                        t.TempDir(),
	}
	for key, value := range overrides {
		values[key] = value
	}
	env := make([]string, 0, len(os.Environ())+len(values))
	for _, item := range os.Environ() {
		key, _, _ := strings.Cut(item, "=")
		if _, replaced := values[key]; !replaced {
			env = append(env, item)
		}
	}
	for key, value := range values {
		env = append(env, key+"="+value)
	}
	return env
}

// registerTestPool saves a one-slot antigravity pool for a checkout, as the
// desktop and configured client do, and returns its ID.
func registerTestPool(t *testing.T, ctx context.Context, state, profile, project, directory string, command []string) string {
	t.Helper()
	client, _, err := gatewayclient.NewForProfile("", profile, "")
	if err != nil {
		t.Fatal(err)
	}
	local, err := storage.Open(ctx, state)
	if err != nil {
		t.Fatal(err)
	}
	defer local.Close()
	pool, err := local.CreateWorkerPool(ctx, storage.WorkerPool{ID: uuid.NewString(), Server: client.Endpoint(), Project: project,
		Directory: directory, Provider: "antigravity", OS: workerTestOS(), Command: command, SlotCount: 1})
	if err != nil {
		t.Fatal(err)
	}
	return pool.ID
}
