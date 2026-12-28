//go:build !unix

package client

import "os"

func clientReloadSignals() (<-chan os.Signal, func()) {
	return nil, func() {}
}
