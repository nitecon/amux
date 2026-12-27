package update

import (
	"context"
	"path/filepath"
	"time"

	"github.com/rs/zerolog/log"
)

// CheckInterval is how often a running client looks for a new release.
const CheckInterval = 15 * time.Minute

// Watch looks for a newer release now and then every interval until ctx ends,
// and hands each one it stages to install. A pass does nothing while enabled
// reports false, or when executable is not an installed release, so a source
// build is never replaced.
func Watch(ctx context.Context, executable string, interval time.Duration, enabled func() bool, install func(archive string) error) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if version, err := checkOnce(ctx, executable, enabled, Stage, install); err != nil {
			log.Warn().Err(err).Msg("automatic amux update")
		} else if version != "" {
			log.Info().Str("version", version).Msg("installing amux update")
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// checkOnce returns the version it handed to install, or "" when there was
// nothing to do.
func checkOnce(ctx context.Context, executable string, enabled func() bool,
	stage func(context.Context, string) (string, UpdateInfo, error), install func(string) error) (string, error) {
	if !enabled() {
		return "", nil
	}
	if _, err := readInstalled(filepath.Dir(executable)); err != nil {
		return "", nil
	}
	archive, info, err := stage(ctx, executable)
	if err != nil || !info.Available {
		return "", err
	}
	return info.Version, install(archive)
}

// Apply installs a staged update over the running installation. Only platforms
// that can replace a running executable support it; each amux process then
// restarts once WaitReplaced reports the new binary.
func Apply(executable, archive string) error {
	_, err := applyStaged(executable, archive)
	return err
}

// Restart replaces this process with executable run with args, where the
// platform allows it, and otherwise starts it as a new process.
func Restart(executable string, args []string) error {
	return native.Restart(executable, args)
}
