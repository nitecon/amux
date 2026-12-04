package amuxruntime

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/nitecon/amux/config"
	gatewayclient "github.com/nitecon/amux/gateway/client"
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
