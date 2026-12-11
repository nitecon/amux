package config

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/nitecon/amux/storage"
)

type fleetSource interface {
	ProviderSettings(context.Context) ([]storage.ProviderSetting, error)
	PrivilegedProjects(context.Context) ([]string, error)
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

// validatePrivilegedProjects accepts only explicit project IDs. Privileged
// execution has no wildcard or fleet-wide form.
func validatePrivilegedProjects(projects []string) error {
	seen := make(map[string]bool, len(projects))
	for _, project := range projects {
		if project == "" || strings.TrimSpace(project) != project || strings.Contains(project, "*") {
			return fmt.Errorf("invalid project ID %q; list each project explicitly", project)
		}
		if seen[project] {
			return fmt.Errorf("duplicate project ID %q", project)
		}
		seen[project] = true
	}
	return nil
}

// fleetPrivileged returns the projects that both the gateway and this device
// list for privileged execution. A device that lists none never asks the gateway.
func fleetPrivileged(ctx context.Context, gateway fleetSource, local []string) ([]string, error) {
	if len(local) == 0 {
		return nil, nil
	}
	approved, err := gateway.PrivilegedProjects(ctx)
	if err != nil {
		return nil, fmt.Errorf("load fleet privileged projects: %w", err)
	}
	var enabled []string
	for _, project := range local {
		if slices.Contains(approved, project) {
			enabled = append(enabled, project)
		}
	}
	return enabled, nil
}

// Privileged reports whether the gateway and this device both permit
// non-interactive sudo for the project's agents.
func (config Client) Privileged(project string) bool {
	return slices.Contains(config.privileged, project)
}
