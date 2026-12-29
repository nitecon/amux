//go:build desktop

package desktop

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/client/control"
	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/desktop/hud"
	"github.com/nitecon/amux/gateway"
	"github.com/nitecon/amux/update"
)

func desktopCLI() (string, error) {
	executable, err := os.Executable()
	if err != nil {
		return "", err
	}
	directory := filepath.Dir(executable)
	if runtime.GOOS == "windows" {
		return filepath.Join(directory, "amux.exe"), nil
	}
	packaged := filepath.Join(directory, "amux")
	if runtime.GOOS == "linux" {
		suffixed := filepath.Join(directory, "amux.bin")
		if filepath.Ext(executable) == ".bin" {
			if _, err := exec.LookPath(suffixed); err == nil {
				return suffixed, nil
			}
		}
		if _, err := exec.LookPath(packaged); err != nil {
			if _, err := exec.LookPath(suffixed); err == nil {
				return suffixed, nil
			}
		}
	}
	return packaged, nil
}

func scheduleDesktopUpdate(ctx, lifetime context.Context, cli, settings, endpoint, archive string, args []string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// Refuse before stopping the client, so a refused update disturbs nothing.
	if err := update.CheckInstallable(cli); err != nil {
		return fmt.Errorf("schedule update: %w", err)
	}
	if settings != "" {
		if err := stopLocalClient(ctx, settings); err != nil {
			return err
		}
	}
	if err := update.StartApply(cli, archive, nil, append([]string{}, args...)); err != nil {
		if settings != "" {
			clientCLI, resolveErr := amuxCLIPath()
			if resolveErr == nil {
				resolveErr = startOrAttachClient(ctx, lifetime, clientCLI, settings, endpoint)
			}
			if resolveErr != nil {
				return fmt.Errorf("schedule update: %w; restart local client: %v", err, resolveErr)
			}
		}
		return fmt.Errorf("schedule update: %w", err)
	}
	return nil
}

func stopLocalClient(ctx context.Context, settings string) error {
	if lock, err := gateway.LockProfile(settings); err == nil {
		return lock.Close()
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	lock, err := shutdownClientAndLockProfile(ctx, settings, nil)
	if err != nil {
		return fmt.Errorf("stop local client: %w", err)
	}
	return lock.Close()
}

// shutdownClientAndLockProfile returns the acquired lock to the caller. If a
// replacement check succeeds while the profile is locked, it returns no lock.
func shutdownClientAndLockProfile(ctx context.Context, path string, replacementReady func(context.Context) (bool, error)) (*os.File, error) {
	if _, err := control.Request(ctx, path, http.MethodPost, "/shutdown", nil); err != nil {
		return nil, fmt.Errorf("request client shutdown: %w", err)
	}
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for ctx.Err() == nil {
		if lock, err := gateway.LockProfile(path); err == nil {
			return lock, nil
		}
		if replacementReady != nil {
			if ready, err := replacementReady(ctx); err != nil || ready {
				return nil, err
			}
		}
		select {
		case <-ctx.Done():
		case <-tick.C:
		}
	}
	return nil, fmt.Errorf("wait for client profile lock: %w", ctx.Err())
}

// Switch an existing client only when the desktop's gateway selection changed.
func writeClientConfig(ctx context.Context, path, enrollment, endpoint, preferences, journal string, switchGateway bool, hosted *config.HostedGateway) error {
	existing, err := config.ReadClient(path)
	hadConfig := err == nil
	switch {
	case err == nil:
		if filepath.Clean(existing.EnrolledProfile) == filepath.Clean(enrollment) && config.SameHostedGateway(existing.HostedGateway, hosted) {
			return nil
		}
		if !switchGateway {
			return fmt.Errorf("local client configuration refers to a different enrollment profile")
		}
		if existing.WorkerJournal != "" {
			journal = existing.WorkerJournal
		}
	case !errors.Is(err, os.ErrNotExist):
		return err
	}
	if journal != "" {
		journal, err = filepath.Abs(journal)
		if err != nil {
			return err
		}
	}
	settings := config.Client{EnrolledProfile: enrollment, HostedGateway: hosted, WorkerJournal: journal, Providers: []string{"antigravity", "codex", "claude"}}
	if hadConfig {
		settings.Providers = existing.Providers
		settings.WorkPreferences = existing.WorkPreferences
		settings.TaskToolsCommand = existing.TaskToolsCommand
		settings.ProjectsDirectory = existing.ProjectsDirectory
		settings.AutoUpdate = existing.AutoUpdate
		settings.AutoPull = existing.AutoPull
	}
	if preferences != "" {
		prefs, err := hud.LoadNavigationPreferences(preferences)
		if err != nil {
			return err
		}
		directory, bindings := prefs.ClientCheckoutSettings(endpoint)
		if filepath.Base(enrollment) == "local-client.json" && endpoint == "https://127.0.0.1:7913" {
			oldDirectory, oldBindings := prefs.ClientCheckoutSettings("http://127.0.0.1:7913")
			if directory == "" {
				directory = oldDirectory
			}
			for project, checkout := range oldBindings {
				if bindings[project] == "" {
					bindings[project] = checkout
				}
			}
		}
		if !hadConfig {
			settings.ProjectsDirectory = directory
			settings.AutoPull = prefs.AutoPull
		}
		settings.Projects = bindings
	}
	if filepath.Clean(existing.EnrolledProfile) == filepath.Clean(enrollment) {
		settings.Projects = existing.Projects
		settings.ProjectURLs = existing.ProjectURLs
	}
	if err := settings.Validate(); err != nil {
		return err
	}
	lock, lockErr := gateway.LockProfile(path)
	if lockErr != nil && switchGateway && hadConfig {
		waitCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		lock, lockErr = shutdownClientAndLockProfile(waitCtx, path, nil)
		if lockErr != nil {
			return fmt.Errorf("stop previous local client: %w", lockErr)
		}
	}
	if lockErr != nil {
		return lockErr
	}
	defer lock.Close()
	if latest, err := config.ReadClient(path); err == nil {
		if filepath.Clean(latest.EnrolledProfile) == filepath.Clean(enrollment) && config.SameHostedGateway(latest.HostedGateway, hosted) {
			return nil
		}
		if !switchGateway || latest.EnrolledProfile != existing.EnrolledProfile || !config.SameHostedGateway(latest.HostedGateway, existing.HostedGateway) {
			return fmt.Errorf("local client configuration changed during gateway selection")
		}
		settings.ExcludedProjects = latest.ExcludedProjects
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return config.SaveClient(path, settings)
}

// startOrAttachClient starts the local client, or attaches to a running one of
// the same build. A client it starts is killed when lifetime ends.
func startOrAttachClient(ctx, lifetime context.Context, cli, path, endpoint string) error {
	expected, err := control.ExecutableDigest(cli)
	if err != nil {
		return fmt.Errorf("identify companion amux binary: %w", err)
	}
	probe := func(ctx context.Context) (reachable, matches bool, err error) {
		probeCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		defer cancel()
		response, err := control.Open(probeCtx, path, http.MethodGet, "/status", nil)
		if err != nil {
			return false, false, nil
		}
		defer response.Body.Close()
		status, err := io.ReadAll(io.LimitReader(response.Body, 4096))
		if err != nil {
			return false, false, err
		}
		if got := strings.TrimSpace(string(status)); got != endpoint {
			return true, false, fmt.Errorf("local client is attached to %q instead of %q", got, endpoint)
		}
		return true, response.Header.Get(control.BuildHeader) == expected, nil
	}
	reachable, matches, err := probe(ctx)
	if err != nil || matches {
		return err
	}
	if reachable {
		restartCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		lock, err := shutdownClientAndLockProfile(restartCtx, path, func(ctx context.Context) (bool, error) {
			_, matches, err := probe(ctx)
			return matches, err
		})
		if err != nil {
			return fmt.Errorf("restart outdated local client: %w", err)
		}
		if lock == nil {
			return nil
		}
		_ = lock.Close()
	}
	// --desktop marks the client as one a desktop stops when it closes.
	command := exec.CommandContext(lifetime, cli, "headless", "--desktop")
	hideClientWindow(command)
	log, err := os.OpenFile(filepath.Join(filepath.Dir(path), "client.log"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	defer log.Close()
	command.Stdout, command.Stderr = log, log
	if err := command.Start(); err != nil {
		return fmt.Errorf("start local client: %w", err)
	}
	go command.Wait()

	deadline := time.NewTimer(30 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return fmt.Errorf("local client did not become ready; see %s", log.Name())
		case <-tick.C:
			if reachable, matches, err := probe(ctx); err != nil || matches {
				return err
			} else if reachable {
				return fmt.Errorf("local client started with a different build; see %s", log.Name())
			}
		}
	}
}

func hostedGatewaySettings(prefs *hud.GatewayPreferences) (*config.HostedGateway, error) {
	host := "127.0.0.1"
	if prefs.RemoteHosting {
		var err error
		host, err = hud.NormalizeAdvertisedHost(prefs.AdvertisedHost)
		if err != nil {
			return nil, err
		}
	}
	if prefs.ServerInstanceID == "" {
		id, err := uuid.NewV7()
		if err != nil {
			return nil, err
		}
		prefs.ServerInstanceID = id.String()
	}
	return &config.HostedGateway{InstanceID: prefs.ServerInstanceID, AdvertisedHost: host, RemoteHosting: prefs.RemoteHosting}, nil
}

// stopDesktopClient stops the local client when a desktop started it, so
// nothing of amux keeps running once the window has closed. A client started
// another way, such as by a service manager, is left running.
func stopDesktopClient(ctx context.Context, settings string) error {
	probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	response, err := control.Open(probeCtx, settings, http.MethodGet, "/status", nil)
	if err != nil {
		return nil
	}
	response.Body.Close()
	if response.Header.Get(control.DesktopHeader) != "true" {
		return nil
	}
	return stopLocalClient(ctx, settings)
}
