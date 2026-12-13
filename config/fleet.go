package config

import (
	"context"
	"fmt"

	"github.com/nitecon/amux/storage"
)

type fleetSource interface {
	ProviderSettings(context.Context) ([]storage.ProviderSetting, error)
	AutoUpdate(context.Context) (bool, error)
}

// fleetAutoUpdate reads the gateway's auto-update switch. This device can only turn it off.
func fleetAutoUpdate(ctx context.Context, gateway fleetSource, local *bool) (bool, error) {
	enabled, err := gateway.AutoUpdate(ctx)
	if err != nil {
		return false, fmt.Errorf("load fleet update settings: %w", err)
	}
	return enabled && (local == nil || *local), nil
}

// fleetProviders reads the gateway's provider switches and applies this device's optional provider selection.
func fleetProviders(ctx context.Context, gateway fleetSource, local []string) ([]string, error) {
	settings, err := gateway.ProviderSettings(ctx)
	if err != nil {
		return nil, fmt.Errorf("load fleet provider settings: %w", err)
	}
	enabled := make([]string, 0, len(settings))
	for _, provider := range settings {
		if !provider.Enabled {
			continue
		}
		if local == nil {
			enabled = append(enabled, provider.ID)
		} else {
			for _, allowed := range local {
				if allowed == provider.ID {
					enabled = append(enabled, provider.ID)
					break
				}
			}
		}
	}
	return enabled, nil
}
