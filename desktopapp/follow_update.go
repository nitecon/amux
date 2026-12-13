package desktopapp

import (
	"context"
	"net/http"
	"time"

	"github.com/nitecon/amux/clientcontrol"
)

// followClientUpdate calls restart once an auto update has replaced the
// desktop's executable and the local client, which installs updates, already
// runs the installed build. Waiting for the client keeps a restarting desktop
// from stopping a client that is still finishing a provider turn.
func followClientUpdate(ctx context.Context, executable, cli, clientConfig string, restart func()) {
	started, err := clientcontrol.ExecutableDigest(executable)
	if err != nil {
		return
	}
	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		if desktopReplaced(ctx, executable, started, cli, clientConfig) {
			restart()
			return
		}
	}
}

func desktopReplaced(ctx context.Context, executable, started, cli, clientConfig string) bool {
	current, err := clientcontrol.ExecutableDigest(executable)
	if err != nil || current == started {
		return false
	}
	installed, err := clientcontrol.ExecutableDigest(cli)
	if err != nil {
		return false
	}
	probe, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	response, err := clientcontrol.Open(probe, clientConfig, http.MethodGet, "/status", nil)
	if err != nil {
		return false
	}
	defer response.Body.Close()
	return response.Header.Get(clientcontrol.BuildHeader) == installed
}
