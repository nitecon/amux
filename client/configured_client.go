package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/client/control"
	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/update"
	"github.com/nitecon/amux/worker"
	"github.com/rs/zerolog/log"
)

type configuredPoolKey struct {
	project, provider string
}

type configuredPoolRun struct {
	directory string
	drain     chan struct{}
	draining  bool
}

type configuredPoolExit struct {
	key configuredPoolKey
	err error
}

// retryUnavailable repeats a startup gateway request until the gateway
// answers. Any other failure, such as rejected credentials or invalid
// settings, is returned at once.
func retryUnavailable(ctx context.Context, wait func(context.Context, time.Duration) error, request func() error) error {
	delay := time.Second
	for {
		err := request()
		if err == nil || !gatewayclient.Retryable(err) {
			return err
		}
		log.Warn().Err(err).Dur("retry_in", delay).Msg("gateway is not answering; client startup is waiting")
		if err := wait(ctx, delay); err != nil {
			return err
		}
		delay = min(2*delay, 30*time.Second)
	}
}

func runConfiguredClient(parent context.Context, path, state string, desktop bool, stdout, stderr io.Writer) error {
	owner, err := gateway.LockProfile(path)
	if err != nil {
		return err
	}
	defer owner.Close()
	if err := config.LoadClient(path); err != nil {
		return fmt.Errorf("load client configuration: %w", err)
	}

	settings := config.Get()
	if state == "" {
		state = settings.WorkerJournal
	}
	if state == "" {
		state = filepath.Join(filepath.Dir(path), "workers.db")
	}

	lock, err := gateway.LockProfile(state)
	if err != nil {
		return err
	}
	defer lock.Close()
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		// Windows cannot replace a running executable, so its desktop installs updates.
		go update.Watch(ctx, executable, update.CheckInterval, func() bool { return config.Get().AutoUpdateEnabled() },
			func(archive string) error { return update.Apply(executable, archive) })
	}
	build, err := control.ExecutableDigest(executable)
	if err != nil {
		return fmt.Errorf("identify running client binary: %w", err)
	}
	if hosted := settings.HostedGateway; hosted != nil {
		startup, stopStartup := context.WithTimeout(ctx, 20*time.Second)
		_, _, stopGateway, err := gateway.StartProcess(startup, executable, filepath.Dir(settings.EnrolledProfile), hosted.InstanceID, hosted.AdvertisedHost, hosted.RemoteHosting, stderr)
		stopStartup()
		if err != nil {
			return fmt.Errorf("start configured local gateway: %w", err)
		}
		defer stopGateway()
	}
	client, err := gatewayclient.FromConfig()
	if err != nil {
		return err
	}
	// The gateway may be restarting, for example for the same update.
	if err := retryUnavailable(ctx, func(ctx context.Context, delay time.Duration) error {
		select {
		case <-time.After(delay):
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}, func() error { return config.LoadClientFleet(ctx, path, client) }); err != nil {
		return err
	}
	settings = config.Get()
	store, err := storage.Open(ctx, state)
	if err != nil {
		return err
	}
	defer store.Close()
	stopWorktreeReconciliation := startWorktreeReconciliation(ctx, client)
	defer stopWorktreeReconciliation()
	if settings.HostedGateway != nil && client.Endpoint() == config.LocalGatewayEndpoint {
		if err := store.UpgradeLoopbackWorkerOrigins(ctx); err != nil {
			return fmt.Errorf("upgrade local gateway worker journal: %w", err)
		}
	}
	hostname, err := os.Hostname()
	if err != nil {
		return err
	}

	tools := worker.NativeToolsConfig{Executable: executable, Server: client.Endpoint(),
		EnrolledProfile: settings.EnrolledProfile, APIKeyEnv: settings.APIKeyEnv,
		WorkPreferencesPath: settings.WorkPreferences}
	open := worker.OpenWithNativeTools(tools)
	active := make(map[configuredPoolKey]*configuredPoolRun)
	exits := make(chan configuredPoolExit)
	backoffs := make(map[configuredPoolKey]*poolBackoff)
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		worker.WatchAssignments(ctx, store, client)
	}()
	defer func() {
		cancel()
		for len(active) > 0 {
			delete(active, (<-exits).key)
		}
		<-watchDone
	}()

	bindings, bindingErr := configuredBindings(ctx, client, settings)
	if bindingErr != nil {
		fmt.Fprintf(stderr, "waiting for client project bindings: %v\n", bindingErr)
	}
	reloads := make(chan clientReload)
	signals, stopSignals := clientReloadSignals()
	defer stopSignals()
	capabilityKnown := false
	type workspaceSnapshot struct {
		control.Workspace
		providers []string
	}
	executionCheckout := func(workspace control.Workspace, project string) string {
		if workspace.ExcludedProjects[project] {
			return ""
		}
		return workspace.Projects[project]
	}
	var currentWorkspace atomic.Value
	fleetChanged := make(chan struct{}, 1)
	wakeFleet := func() {
		select {
		case fleetChanged <- struct{}{}:
		default:
		}
	}
	publishWorkspace := func(settings config.Client) {
		autoPull := settings.AutoPullEnabled()
		currentWorkspace.Store(workspaceSnapshot{control.Workspace{
			ProjectsDirectory: settings.ProjectsDirectory, Projects: bindings, ExcludedProjects: settings.ExcludedProjects, AutoPull: &autoPull,
		}, settings.Providers})
		wakeFleet()
	}
	publishWorkspace(settings)
	autoPull := startAutoPull(ctx, func() []string {
		workspace := currentWorkspace.Load().(workspaceSnapshot)
		directories := make([]string, 0, len(workspace.Projects))
		for _, directory := range workspace.Projects {
			directories = append(directories, directory)
		}
		return directories
	})
	defer autoPull.stop()
	if settings.EnrolledProfile != "" {
		fleetCtx, stopFleet := context.WithCancel(ctx)
		fleetDone := make(chan struct{})
		go func() {
			defer close(fleetDone)
			runFleetConversations(fleetCtx, store, client, open, nil, func(project, provider string) string {
				workspace := currentWorkspace.Load().(workspaceSnapshot)
				for _, enabled := range workspace.providers {
					if enabled == provider {
						return executionCheckout(workspace.Workspace, project)
					}
				}
				return ""
			}, fleetChanged, stderr)
		}()
		defer func() { stopFleet(); <-fleetDone }()
	}
	stopControl, err := control.Serve(path, client.Endpoint(), build, desktop, func(requestCtx context.Context, change *control.CheckoutChange) (string, error) {
		return submitClientReload(requestCtx, reloads, ctx.Done(), change)
	}, func(mux *http.ServeMux) {
		mux.Handle("POST /checkout", configuredCheckoutHandler(client, reloads, ctx.Done(), func() string {
			return currentWorkspace.Load().(workspaceSnapshot).Workspace.ProjectsDirectory
		}))
		mux.HandleFunc("GET /workspace", func(w http.ResponseWriter, r *http.Request) {
			workspace := currentWorkspace.Load().(workspaceSnapshot).Workspace
			workspace.LocalCheckouts = projectid.DiscoverLocalCheckouts(r.Context(), workspace.ProjectsDirectory)
			_ = json.NewEncoder(w).Encode(workspace)
		})
		mux.HandleFunc("POST /shutdown", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "0")
			w.WriteHeader(http.StatusOK)
			_ = http.NewResponseController(w).Flush()
			cancel()
		})
	})
	if err != nil {
		return err
	}
	defer stopControl()
	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()

	type providerCheck struct {
		available bool
		at        time.Time
	}
	checks := make(map[string]providerCheck)
	reconcile := func() string {
		settings := config.Get()
		publishWorkspace(settings)
		wanted := make(map[configuredPoolKey]string)
		report := make([]storage.CheckoutReportItem, 0, len(bindings))
		var failures []string
		for project, directory := range bindings {
			checkout, err := projectid.ResolveCheckout(ctx, directory)
			if err != nil {
				report = append(report, storage.CheckoutReportItem{Project: project, Unavailable: true})
				failures = append(failures, fmt.Sprintf("%s: %v", project, err))
				continue
			}
			// The origin is display metadata for cloning elsewhere; a checkout
			// without a readable one is still reported.
			origin, _ := projectid.CloneOrigin(ctx, checkout.Directory)
			report = append(report, storage.CheckoutReportItem{Project: project, Origin: origin})
			if settings.ExcludedProjects[project] {
				continue
			}
			for _, provider := range settings.Providers {
				wanted[configuredPoolKey{project, provider}] = checkout.Directory
			}
		}
		if !capabilityKnown && len(wanted) > 0 {
			capabilityCtx, stop := context.WithTimeout(ctx, 5*time.Second)
			supported, err := client.SupportsNativeWorkerAssignment(capabilityCtx)
			stop()
			if err != nil {
				failures = append(failures, fmt.Sprintf("check gateway assignment capability: %v", err))
			} else if !supported {
				failures = append(failures, "gateway does not support native assignments")
			} else {
				capabilityKnown = true
			}
		}
		var draining []string
		for key, run := range active {
			if run.directory != wanted[key] && !run.draining {
				run.draining = true
				close(run.drain)
			}
			if run.draining {
				draining = append(draining, key.project+"/"+key.provider)
			}
		}
		saved, err := store.WorkerPools(ctx, client.Endpoint())
		if err != nil {
			failures = append(failures, err.Error())
		} else {
			pools := make(map[configuredPoolKey]*storage.WorkerPool)
			probes := make(map[string]string)
			for key, directory := range wanted {
				if !capabilityKnown || active[key] != nil {
					continue
				}
				if backoff := backoffs[key]; backoff.waiting(time.Now()) {
					failures = append(failures, fmt.Sprintf("%s/%s: unhealthy after %d identical failures, retrying at %s: %s", key.project, key.provider, backoff.repeats, backoff.until.Format(time.RFC3339), backoff.last))
					continue
				}
				pool, err := configuredPool(ctx, store, client.Endpoint(), key, directory, saved)
				if err != nil {
					failures = append(failures, fmt.Sprintf("%s/%s: %v", key.project, key.provider, err))
					continue
				}
				pools[key] = pool
				if len(pool.Command) == 0 && time.Since(checks[key.provider].at) >= time.Minute {
					probes[key.provider] = directory
				}
			}
			type checkResult struct {
				provider  string
				available bool
			}
			probeCtx, stopProbes := context.WithTimeout(ctx, 4*time.Second)
			results := make(chan checkResult, len(probes))
			for provider, directory := range probes {
				go func() {
					results <- checkResult{provider, worker.ProviderAvailable(probeCtx, provider, directory)}
				}()
			}
			for range probes {
				result := <-results
				checks[result.provider] = providerCheck{available: result.available, at: time.Now()}
			}
			stopProbes()
			for key, pool := range pools {
				if len(pool.Command) == 0 && !checks[key.provider].available {
					failures = append(failures, fmt.Sprintf("%s/%s: provider unavailable", key.project, key.provider))
					continue
				}
				directory := wanted[key]
				run := &configuredPoolRun{directory: directory, drain: make(chan struct{})}
				active[key] = run
				go func() {
					err := worker.RunPool(ctx, worker.PoolConfig{
						Store: store, Client: client, PoolID: pool.ID, Open: open,
						Maintenance: worktreeMaintenance(client), Drain: run.drain,
						StreamAssignments: true, PresenceChanged: wakeFleet,
						ReduceTaskAgentLimit: client.ReduceTaskAgentLimit,
					})
					exits <- configuredPoolExit{key, err}
				}()
			}
		}
		reportCtx, stop := context.WithTimeout(ctx, 5*time.Second)
		defer stop()
		if _, err := client.SyncCheckouts(reportCtx, hostname, report); err != nil {
			failures = append(failures, err.Error())
		}
		sort.Strings(draining)
		sort.Strings(failures)
		return fmt.Sprintf("Applied %d project bindings; draining [%s]; failures [%s].", len(bindings), strings.Join(draining, ", "), strings.Join(failures, "; "))
	}

	reload := func(change *control.CheckoutChange) string {
		settings := config.Get()
		wasAutoPull := settings.AutoPullEnabled()
		checkReload := func(candidate config.Client) error {
			if candidate.EnrolledProfile != settings.EnrolledProfile || candidate.GatewayEndpoint != settings.GatewayEndpoint ||
				candidate.APIKeyEnv != settings.APIKeyEnv || candidate.TaskToolsCommand != settings.TaskToolsCommand || candidate.WorkPreferences != settings.WorkPreferences {
				return fmt.Errorf("changing gateway credentials or task tool settings requires restarting the client")
			}
			if !config.SameHostedGateway(settings.HostedGateway, candidate.HostedGateway) {
				return fmt.Errorf("changing hosted_gateway requires restarting the client")
			}
			if candidate.WorkerJournal != settings.WorkerJournal {
				return fmt.Errorf("changing worker_journal requires restarting the client")
			}
			return nil
		}
		if change != nil {
			candidate, err := config.ReadClient(path)
			if err == nil {
				err = checkReload(candidate)
			}
			if err != nil {
				return "Rejected configuration: " + err.Error()
			}
			if change.ExcludeExecution != nil {
				if *change.ExcludeExecution {
					if candidate.ExcludedProjects == nil {
						candidate.ExcludedProjects = make(map[string]bool)
					}
					candidate.ExcludedProjects[change.Project] = true
				} else {
					delete(candidate.ExcludedProjects, change.Project)
				}
			} else if change.AutoPull != nil {
				value := *change.AutoPull
				candidate.AutoPull = &value
			} else if change.ProjectsDirectory != nil {
				candidate.ProjectsDirectory = *change.ProjectsDirectory
			} else if change.Checkout == "" {
				delete(candidate.Projects, change.Project)
			} else {
				if candidate.Projects == nil {
					candidate.Projects = make(map[string]string)
				}
				candidate.Projects[change.Project] = change.Checkout
			}
			if err := config.SaveClient(path, candidate); err != nil {
				return "Rejected configuration: " + err.Error()
			}
		}
		var candidateBindings map[string]string
		err := config.LoadClientFleet(ctx, path, client, func(candidate config.Client) error {
			if err := checkReload(candidate); err != nil {
				return err
			}
			recreate := ""
			if change != nil && change.Recreate {
				recreate = change.Project
			}
			var err error
			candidateBindings, err = resolveConfiguredBindings(ctx, client, candidate, recreate)
			return err
		})
		if err != nil {
			return "Rejected configuration: " + err.Error()
		}
		bindings, bindingErr = candidateBindings, nil
		result := reconcile()
		nowAutoPull := config.Get().AutoPullEnabled()
		if !nowAutoPull {
			autoPull.setEnabled(ctx, false)
		} else if !wasAutoPull {
			autoPull.setEnabled(ctx, true)
		}
		return result
	}
	if bindingErr == nil {
		fmt.Fprintln(stdout, reconcile())
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-signals:
			fmt.Fprintln(stdout, reload(nil))
		case request := <-reloads:
			result := reload(request.change)
			fmt.Fprintln(stdout, result)
			request.reply <- result
		case <-tick.C:
			if updated, err := configuredBindings(ctx, client, config.Get()); err == nil {
				bindings, bindingErr = updated, nil
			}
			if bindingErr == nil {
				reconcile()
			}
		case exit := <-exits:
			run := active[exit.key]
			delete(active, exit.key)
			if exit.err != nil {
				fmt.Fprintf(stderr, "project %s/%s: worker stopped: %v\n", exit.key.project, exit.key.provider, exit.err)
			}
			if backoffs[exit.key] == nil {
				backoffs[exit.key] = &poolBackoff{}
			}
			if delay := backoffs[exit.key].record(exit.err, time.Now()); delay > 0 {
				fmt.Fprintf(stderr, "project %s/%s: unhealthy after %d identical failures; next restart in %s\n", exit.key.project, exit.key.provider, backoffs[exit.key].repeats, delay)
			}
			if run.draining {
				reconcile()
			}
		}
	}
}

func configuredBindings(parent context.Context, client *gatewayclient.Client, settings config.Client) (map[string]string, error) {
	return resolveConfiguredBindings(parent, client, settings, "")
}

func resolveConfiguredBindings(parent context.Context, client *gatewayclient.Client, settings config.Client, recreate string) (map[string]string, error) {
	return resolveBindings(parent, client, settings, recreate, projectid.DiscoverLocalCheckouts, projectid.ResolveCheckout)
}

func resolveBindings(parent context.Context, client *gatewayclient.Client, settings config.Client, recreate string,
	discover func(context.Context, string) []projectid.LocalCheckout,
	resolve func(context.Context, string) (projectid.Identity, error),
) (map[string]string, error) {
	bindings := make(map[string]string, len(settings.Projects))
	if settings.ProjectsDirectory != "" {
		info, err := os.Stat(settings.ProjectsDirectory)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("projects_directory is not a directory")
		}
	}
	if settings.ProjectsDirectory == "" && len(settings.Projects) == 0 && len(settings.ProjectURLs) == 0 {
		return bindings, nil
	}
	ctx, cancel := context.WithTimeout(parent, 20*time.Second)
	defer cancel()
	inventory, err := client.Projects(ctx)
	if err != nil {
		return nil, fmt.Errorf("read gateway projects: %w", err)
	}
	checkouts := make(map[string]string)
	for _, checkout := range discover(ctx, settings.ProjectsDirectory) {
		if checkout.CanonicalRemote != nil && checkouts[*checkout.CanonicalRemote] == "" {
			checkouts[*checkout.CanonicalRemote] = checkout.Directory
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	byID := make(map[string]storage.ProjectOverview, len(inventory))
	byRemote := make(map[string][]string)
	for _, project := range inventory {
		byID[project.Ident] = project
		if project.ArchivedAt != nil || project.CanonicalRemote == nil {
			continue
		}
		remote, err := projectid.CanonicalRemote(*project.CanonicalRemote)
		if err == nil {
			byRemote[remote] = append(byRemote[remote], project.Ident)
			if directory := checkouts[remote]; directory != "" {
				bindings[project.Ident] = directory
			}
		}
	}
	pending := make(map[string]string)
	for id, path := range settings.Projects {
		checkout, err := resolve(ctx, path)
		if err != nil {
			return nil, fmt.Errorf("project %s: %w", id, err)
		}
		if project, exists := byID[id]; exists {
			if project.ArchivedAt != nil {
				return nil, fmt.Errorf("project %q is archived on the gateway", id)
			}
			if err := projectid.ValidateBinding(project.Kind, project.CanonicalRemote, checkout); err != nil {
				return nil, fmt.Errorf("project %s: %w", id, err)
			}
		} else {
			if _, err := projectid.ParseRemote(checkout.Upstream); err != nil || projectid.SanitizeIdent(id) != id {
				return nil, fmt.Errorf("new project %q requires a valid project ID and Git origin", id)
			}
			pending[id] = checkout.Upstream
			byRemote[checkout.Upstream] = append(byRemote[checkout.Upstream], id)
		}
		bindings[id] = checkout.Directory
	}
	for _, url := range settings.ProjectURLs {
		repo, err := projectid.ParseRemote(url)
		if err != nil {
			return nil, err
		}
		ids := byRemote[repo.Canonical]
		switch len(ids) {
		case 0:
			id := projectid.SanitizeIdent(repo.Name)
			if _, exists := byID[id]; exists || pending[id] != "" {
				return nil, fmt.Errorf("project ID %q is already used by a different or archived project", id)
			}
			pending[id] = repo.Canonical
			byRemote[repo.Canonical] = []string{id}
			if directory := checkouts[repo.Canonical]; directory != "" {
				bindings[id] = directory
			}
		case 1:
			// The inventory match or explicit binding already selected the checkout.
		default:
			return nil, fmt.Errorf("configured Git remote %q matches multiple active gateway projects", repo.Canonical)
		}
	}
	if len(pending) == 0 {
		return bindings, nil
	}
	for id, remote := range pending {
		if err := client.RegisterRepository(ctx, id, remote, id == recreate); err != nil {
			var response *gatewayclient.HTTPError
			if id != recreate && errors.As(err, &response) && response.Status == http.StatusGone {
				delete(bindings, id)
				delete(pending, id)
				continue
			}
			return nil, fmt.Errorf("register gateway project %s: %w", id, err)
		}
	}
	if len(pending) == 0 {
		return bindings, nil
	}
	inventory, err = client.Projects(ctx)
	if err != nil {
		return nil, fmt.Errorf("verify registered gateway projects: %w", err)
	}
	for _, project := range inventory {
		expected, exists := pending[project.Ident]
		if !exists || project.ArchivedAt != nil || project.CanonicalRemote == nil {
			continue
		}
		remote, err := projectid.CanonicalRemote(*project.CanonicalRemote)
		if err == nil && remote == expected {
			delete(pending, project.Ident)
		}
	}
	if len(pending) != 0 {
		return nil, fmt.Errorf("gateway did not confirm the configured project registrations")
	}
	return bindings, nil
}

func configuredPool(ctx context.Context, store *storage.Store, endpoint string, key configuredPoolKey, directory string, saved []storage.WorkerPool) (*storage.WorkerPool, error) {
	for _, pool := range saved {
		if pool.Project == key.project && pool.Provider == key.provider && pool.Directory == directory {
			return &pool, nil
		}
	}
	platform := runtime.GOOS
	if platform == "darwin" {
		platform = "macos"
	}
	id := uuid.NewSHA1(uuid.NameSpaceOID, []byte(strings.Join([]string{"amux-config-worker", endpoint, key.project, key.provider, directory}, "\x00")))
	return store.CreateWorkerPool(ctx, storage.WorkerPool{ID: id.String(), Server: endpoint, Project: key.project, Directory: directory, Provider: key.provider, OS: platform})
}
