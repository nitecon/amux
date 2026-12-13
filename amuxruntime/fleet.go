package amuxruntime

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/nitecon/amux/config"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/update"
)

// CloseFleetConversation uses the configured enrolled client without starting
// the companion or its hosted gateway.
func CloseFleetConversation(ctx context.Context, project, id string) error {
	settings := config.Get()
	client, _, err := gatewayclient.NewForProfile(settings.GatewayEndpoint, settings.EnrolledProfile, os.Getenv(settings.APIKeyEnv))
	if err != nil {
		return err
	}
	if err := client.CloseFleetConversation(ctx, project, id); err != nil {
		return fmt.Errorf("close fleet conversation: %w", err)
	}
	return nil
}

func ExportConversation(ctx context.Context, project, id string, dst io.Writer) error {
	settings := config.Get()
	client, _, err := gatewayclient.NewForProfile(settings.GatewayEndpoint, settings.EnrolledProfile, os.Getenv(settings.APIKeyEnv))
	if err != nil {
		return err
	}
	return client.ExportConversation(ctx, project, id, dst)
}

// UpdateOverview reads the gateway's auto-update switch and reports with the configured enrolled client.
func UpdateOverview(ctx context.Context) (*update.Overview, error) {
	settings := config.Get()
	client, _, err := gatewayclient.NewForProfile(settings.GatewayEndpoint, settings.EnrolledProfile, os.Getenv(settings.APIKeyEnv))
	if err != nil {
		return nil, err
	}
	return client.Updates(ctx)
}
