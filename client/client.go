// Package client runs the gateway client used by desktop and headless installations.
package client

import (
	"context"
	"io"
	"os"
	"sync/atomic"
	"time"

	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/update"
)

// Start runs the configured client until it is stopped. Once an update has
// replaced the running binary, the client shuts down and restarts itself with
// args on the installed version. desktop marks a client a desktop started.
func Start(ctx context.Context, state string, desktop bool, args []string, stdout, stderr io.Writer) error {
	path, err := config.DefaultClientPath()
	if err != nil {
		return err
	}
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	var replaced atomic.Bool
	executable, err := os.Executable()
	if err == nil {
		go func() {
			if update.WaitReplaced(ctx, executable, 5*time.Second) {
				replaced.Store(true)
				stop()
			}
		}()
	}
	err = runConfiguredClient(ctx, path, state, desktop, stdout, stderr)
	if replaced.Load() {
		return update.Restart(executable, args)
	}
	return err
}
