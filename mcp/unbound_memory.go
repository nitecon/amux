package mcp

import (
	"context"
	"fmt"
	"os"

	"github.com/nitecon/amux/config"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	projectid "github.com/nitecon/amux/identity/project"
)

// unboundMemoryGateway resolves an authenticated project only when a memory
// tool is called. The checkout's exact canonical origin is the binding.
func unboundMemoryGateway(ctx context.Context, directory string) (*gatewayclient.Client, string, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	checkout, err := projectid.ResolveCheckout(ctx, directory)
	if err != nil {
		return nil, "", fmt.Errorf("memory tools require a Git checkout with a configured origin: %w", err)
	}
	if checkout.Upstream == "" {
		return nil, "", fmt.Errorf("memory tools require a Git checkout with a configured origin")
	}
	path, err := config.DefaultClientPath()
	if err != nil {
		return nil, "", err
	}
	if err = config.LoadClient(path); err != nil {
		return nil, "", fmt.Errorf("load memory gateway configuration: %w", err)
	}
	settings := config.Get()
	client, _, err := gatewayclient.NewForProfile(settings.GatewayEndpoint, settings.EnrolledProfile, os.Getenv(settings.APIKeyEnv))
	if err != nil {
		return nil, "", err
	}
	projects, err := client.Projects(ctx)
	if err != nil {
		return nil, "", fmt.Errorf("load gateway projects: %w", err)
	}
	var project string
	for _, entry := range projects {
		if entry.Kind != "repo" || entry.CanonicalRemote == nil || *entry.CanonicalRemote != checkout.Upstream {
			continue
		}
		if project != "" {
			return nil, "", fmt.Errorf("multiple gateway projects match the checkout origin")
		}
		project = entry.Ident
	}
	if project == "" {
		return nil, "", fmt.Errorf("no gateway project matches the checkout origin")
	}
	current, err := projectid.ResolveCheckout(ctx, directory)
	if err != nil {
		return nil, "", err
	}
	if current.ID != checkout.ID || current.Upstream != checkout.Upstream {
		return nil, "", fmt.Errorf("checkout origin changed while resolving gateway project")
	}
	return client, project, nil
}
