package client

import "github.com/nitecon/amux/config"

// FromConfig opens the transport selected by the active client configuration.
// Callers load configuration through the standard startup loader first.
func FromConfig() (*Client, error) {
	return FromSettings(config.Get())
}

// FromSettings opens the gateway transport for a specific settings snapshot.
func FromSettings(settings config.Client) (*Client, error) {
	client, _, err := NewForProfile(settings.GatewayEndpoint, settings.EnrolledProfile, settings.APIKey())
	return client, err
}
