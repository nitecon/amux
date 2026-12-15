// Package client runs the gateway client used by desktop and headless installations.
package client

import (
	"context"
	"io"

	"github.com/nitecon/amux/config"
)

// Start runs the configured client until it is stopped.
func Start(ctx context.Context, state string, stdout, stderr io.Writer) error {
	path, err := config.DefaultClientPath()
	if err != nil {
		return err
	}
	return runConfiguredClient(ctx, path, state, stdout, stderr)
}
