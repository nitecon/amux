package client

import (
	"os"

	"github.com/nitecon/amux/config"
)

// FromConfig opens the transport selected by the active client configuration.
// Callers load configuration through the standard startup loader first.
func FromConfig() (*Client, error) {
	settings := config.Get()
	client, _, err := NewForProfile(settings.GatewayEndpoint, settings.EnrolledProfile, os.Getenv(settings.APIKeyEnv))
	return client, err
}
