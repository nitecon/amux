package amuxruntime

import (
	"context"
	"fmt"
	"io"

	"github.com/nitecon/amux/config"
)

// CloseFleetConversation uses the configured enrolled client without starting
// the companion or its hosted gateway.
func CloseFleetConversation(ctx context.Context, project, id string) error {
	client, err := configuredGatewayClient(config.Get())
	if err != nil {
		return err
	}
	if err := client.CloseFleetConversation(ctx, project, id); err != nil {
		return fmt.Errorf("close fleet conversation: %w", err)
	}
	return nil
}

func ExportConversation(ctx context.Context, project, id string, dst io.Writer) error {
	client, err := configuredGatewayClient(config.Get())
	if err != nil {
		return err
	}
	return client.ExportConversation(ctx, project, id, dst)
}
