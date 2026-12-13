package amuxruntime

import (
	"context"
	"errors"
	"io"
	"os"

	"github.com/nitecon/amux/config"
)

// errRestartClient ends the client so that it starts again from the installed binary.
var errRestartClient = errors.New("restart client")

func StartClient(ctx context.Context, state string, stdout, stderr io.Writer) error {
	path, err := config.DefaultClientPath()
	if err != nil {
		return err
	}
	// The path of a replaced executable is only reliable before the update.
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	err = runConfiguredClient(ctx, path, state, stdout, stderr)
	if errors.Is(err, errRestartClient) {
		// The client has released its locks, journal and hosted gateway.
		return restartClient(executable)
	}
	return err
}
