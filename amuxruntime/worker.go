package amuxruntime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/conversation"
	"github.com/nitecon/amux/gateway"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker"
	"github.com/nitecon/amux/worksubmission"
	"github.com/nitecon/amux/worktrees"
	"github.com/rs/zerolog/log"
	"github.com/urfave/cli/v3"
)

func runWorker(ctx context.Context, args []string, stdout, stderr io.Writer, getenv func(string) string) error {
	flags := commandFlags("amux worker run", stderr)
	state := new(string)
	flags.Flags = append(flags.Flags, &cli.StringFlag{Name: "state", Value: "", Usage: "local durable worker SQLite path (required)", Destination: state})
	endpoint := new(string)
	flags.Flags = append(flags.Flags, &cli.StringFlag{Name: "server", Value: "", Usage: "gateway HTTP(S) origin (required for a new run)", Destination: endpoint})
	enrolledProfile := new(string)
	flags.Flags = append(flags.Flags, &cli.StringFlag{Name: "enrolled-profile", Value: "", Usage: "enrolled gateway credential manifest", Destination: enrolledProfile})
	runID := new(string)
	flags.Flags = append(flags.Flags, &cli.StringFlag{Name: "run-id", Value: "", Usage: "resume a saved worker run with its exact native session", Destination: runID})
	project := new(string)
	flags.Flags = append(flags.Flags, &cli.StringFlag{Name: "project", Value: "", Usage: "server project identifier for a new run", Destination: project})
	task := new(string)
	flags.Flags = append(flags.Flags, &cli.StringFlag{Name: "task", Value: "", Usage: "server task UUID for a new run", Destination: task})
	directory := new(string)
	flags.Flags = append(flags.Flags, &cli.StringFlag{Name: "directory", Value: "", Usage: "existing checkout directory for a new run", Destination: directory})
	provider := new(string)
	flags.Flags = append(flags.Flags, &cli.StringFlag{Name: "provider", Value: "antigravity", Usage: "native provider (antigravity, codex or claude)", Destination: provider})
	command := new(string)
	flags.Flags = append(flags.Flags, &cli.StringFlag{Name: "agent-command", Value: "", Usage: "optional native stdio command as a JSON string array; no shell", Destination: command})
	prompt := new(string)
	flags.Flags = append(flags.Flags, &cli.StringFlag{Name: "prompt", Value: "", Usage: "initial prompt for a new run; further commands arrive from the gateway", Destination: prompt})
	goalFlag := new(string)
	flags.Flags = append(flags.Flags, &cli.StringFlag{Name: "goal", Value: "", Usage: "select the conversation task goal for this run", Destination: goalFlag})
	keyEnv := new(string)
	flags.Flags = append(flags.Flags, &cli.StringFlag{Name: "api-key-env", Value: "GATEWAY_API_KEY", Usage: "environment variable containing the gateway API credential", Destination: keyEnv})
	taskTools := new(string)
	flags.Flags = append(flags.Flags, &cli.StringFlag{Name: "task-tools-command", Value: "", Usage: "optional Amux MCP executable override", Destination: taskTools})
	noTaskTools := new(bool)
	flags.Flags = append(flags.Flags, &cli.BoolFlag{Name: "no-task-tools", Value: false, Usage: "disable native amux task tools for this launch", Destination: noTaskTools})
	if err := parseCommand(ctx, flags, args); err != nil {
		if errors.Is(err, errCommandHelp) {
			return nil
		}
		return err
	}
	if flags.Args().Len() != 0 {
		return fmt.Errorf("unexpected worker arguments")
	}
	if *enrolledProfile != "" {
		var err error
		*enrolledProfile, err = absoluteEnrolledManifest(*enrolledProfile)
		if err != nil {
			return err
		}
	}
	providerSet := flags.IsSet("provider")
	goalWasSet := flags.IsSet("goal")

	if *state == "" {
		return fmt.Errorf("--state is required")
	}
	if *runID != "" && (*project != "" || *task != "" || *directory != "" || *command != "" || *prompt != "" || goalWasSet) {
		return fmt.Errorf("--run-id resumes saved configuration; creation flags cannot replace it")
	}
	if *runID == "" && ((*endpoint == "" && *enrolledProfile == "") || *project == "" || *task == "" || *directory == "") {
		return fmt.Errorf("new workers require --server or --enrolled-profile, --project, --task and --directory")
	}
	var selectedGoal *string
	if goalWasSet {
		var err error
		selectedGoal, err = storage.NormalizeTaskGoal(goalFlag)
		if err != nil {
			return err
		}
	}
	var nativeCommand []string
	if *command != "" {
		if err := json.Unmarshal([]byte(*command), &nativeCommand); err != nil || len(nativeCommand) == 0 || len(nativeCommand) > 64 || len(*command) > 65536 || nativeCommand[0] == "" {
			return fmt.Errorf("--agent-command must be a nonempty JSON string array")
		}
	}
	lock, err := gateway.LockProfile(*state)
	if err != nil {
		return err
	}
	defer lock.Close()
	local, err := storage.Open(ctx, *state)
	if err != nil {
		return err
	}
	defer local.Close()
	var saved *storage.WorkerRun
	if *runID != "" {
		saved, err = local.WorkerRun(ctx, *runID)
		if err != nil {
			return err
		}
		if *endpoint != "" && *endpoint != saved.Server {
			return fmt.Errorf("saved worker belongs to another gateway")
		}
		if providerSet && *provider != saved.Owner.Provider {
			return fmt.Errorf("saved worker uses provider %q; --provider cannot replace it", saved.Owner.Provider)
		}
		*endpoint = saved.Server
	}
	client, resolvedEndpoint, err := gatewayclient.NewForProfile(*endpoint, *enrolledProfile, getenv(*keyEnv))
	if err != nil {
		return err
	}
	*endpoint = resolvedEndpoint
	if saved == nil {
		// The saved run is written before an initial prompt is queued. If a queue
		// response is lost, resuming the printed run ID retains the original intent.
		saved, _, err = worker.PrepareRun(ctx, local, client, *project, *task, *directory, *provider, nativeCommand, selectedGoal)
		if err != nil {
			return err
		}
	}
	if _, err = fmt.Fprintln(stdout, "worker run", saved.ID, "conversation", saved.ConversationID); err != nil {
		return err
	}
	if *prompt != "" {
		if err = client.Enqueue(ctx, saved.Project, saved.ConversationID, uuid.NewString(), conversation.Command{Kind: "prompt", Text: *prompt}); err != nil {
			return err
		}
	}
	var open worker.Open
	if !*noTaskTools {
		executable := *taskTools
		if executable == "" {
			executable, err = os.Executable()
		} else {
			executable, err = exec.LookPath(executable)
			if err == nil {
				executable, err = filepath.Abs(executable)
			}
		}
		if err != nil {
			return err
		}
		open = worker.OpenWithNativeTools(worker.NativeToolsConfig{Executable: executable, Server: client.Endpoint(), APIKeyEnv: *keyEnv, EnrolledProfile: *enrolledProfile})
	}
	err = worker.Run(ctx, worker.Config{Store: local, Client: client, RunID: saved.ID, Open: open, AdvertisePresence: true,
		Maintenance: WorktreeMaintenance(local, client)})
	if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
		return nil
	}
	return err
}

func RunSavedWorker(ctx context.Context, store *storage.Store, client *gatewayclient.Client, runID, preferences, keyEnv, profile string) error {
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	open := worker.OpenWithNativeTools(worker.NativeToolsConfig{Executable: executable, Server: client.Endpoint(),
		EnrolledProfile: profile, APIKeyEnv: keyEnv, WorkPreferencesPath: preferences})
	return worker.Run(ctx, worker.Config{Store: store, Client: client, RunID: runID, Open: open, AdvertisePresence: true,
		Maintenance: WorktreeMaintenance(store, client)})
}

// WorktreeMaintenance reconciles all configured worktree roots on this host.
func WorktreeMaintenance(store *storage.Store, client *gatewayclient.Client) worker.Maintenance {
	return func(ctx context.Context, run storage.WorkerRun) error {
		return ReconcileWorktrees(ctx, store, client, run)
	}
}

// ReconcileWorktrees is shared by worker hooks and the configured-client timer.
func ReconcileWorktrees(ctx context.Context, store *storage.Store, client *gatewayclient.Client, run storage.WorkerRun) error {
	pools, err := store.WorkerPools(ctx, client.Endpoint())
	if err != nil {
		return err
	}
	var failures []error
	if run.ID == "" {
		settings := config.Get()
		for project, directory := range settings.Projects {
			if !settings.ExcludedProjects[project] {
				if err := worksubmission.ReconcileExternalIntegrations(ctx, client, project, directory); err != nil {
					failures = append(failures, fmt.Errorf("reconcile external integrations for %s: %w", project, err))
				}
			}
		}
	}
	return errors.Join(append(failures, worktrees.CleanupHost(ctx, client, pools, run))...)
}

func startWorktreeReconciliation(ctx context.Context, store *storage.Store, client *gatewayclient.Client) func() {
	return watchWorktreeReconciliation(ctx, client, func(ctx context.Context) error {
		return ReconcileWorktrees(ctx, store, client, storage.WorkerRun{})
	})
}

const reconcilePassTimeout = 30 * time.Minute

// reconcileBackoff doubles from one minute to thirty minutes after failed passes.
var reconcileBackoff = func(failures int) time.Duration {
	return min(time.Minute<<min(failures-1, 5), 30*time.Minute)
}

func watchWorktreeReconciliation(parent context.Context, client *gatewayclient.Client, reconcile func(context.Context) error) func() {
	ctx, cancel := context.WithCancel(parent)
	wake := make(chan struct{}, 1)
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		for ctx.Err() == nil {
			// Ready also invalidates, covering changes made while this host was offline.
			_ = client.WatchNavigation(ctx, func() error {
				select {
				case wake <- struct{}{}:
				default:
				}
				return nil
			})
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
		}
	}()
	done := make(chan struct{})
	go func() {
		defer close(done)
		failures := 0
		run := func() {
			// Each worktree and branch has its own deadline; this only caps a stuck pass.
			workCtx, cancel := context.WithTimeout(ctx, reconcilePassTimeout)
			err := reconcile(workCtx)
			cancel()
			if ctx.Err() != nil {
				return
			}
			if err == nil {
				if failures > 0 {
					log.Info().Int("failed_passes", failures).Msg("managed worktree reconciliation recovered")
				}
				failures = 0
				return
			}
			failures++
			log.Warn().Err(err).Int("failed_passes", failures).Stringer("retry_in", reconcileBackoff(failures)).
				Msg("reconcile managed worktrees is unhealthy")
		}
		run()
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for {
			if failures > 0 {
				// A failing pass would fail the same way on the next wake; retry on
				// the backoff schedule and absorb wakes that arrive meanwhile.
				retry := time.NewTimer(reconcileBackoff(failures))
				select {
				case <-ctx.Done():
					retry.Stop()
					return
				case <-retry.C:
				}
				select {
				case <-wake:
				default:
				}
				run()
				continue
			}
			select {
			case <-ctx.Done():
				return
			case <-wake:
				run()
			case <-ticker.C:
				run()
			}
		}
	}()
	return func() { cancel(); <-watchDone; <-done }
}
