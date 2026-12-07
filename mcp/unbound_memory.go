package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	"github.com/nitecon/amux/config"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/memory"
)

// unboundGlobalMemoryCall recognizes only tools that explicitly select global
// scope. Transfers to a project still require a resolved checkout binding.
func unboundGlobalMemoryCall(name string, raw json.RawMessage) bool {
	var args map[string]json.RawMessage
	if json.Unmarshal(raw, &args) != nil || args == nil {
		return false
	}
	value := func(key string) string {
		var text string
		_ = json.Unmarshal(args[key], &text)
		return text
	}
	switch name {
	case "memory_okf_list", "memory_okf_put":
		project, err := memory.ParseOKFBundle(value("bundle"))
		return err == nil && project == memory.GlobalScopeIdent
	case "memory_copy", "memory_move":
		return value("scope") == "global" && value("to") == memory.GlobalScopeIdent
	case "memory_search", "memory_get", "memory_store", "memory_update", "memory_context", "memory_recall", "memory_forget", "memory_forget_query", "memory_prune", "memory_okf_get", "memory_okf_graph":
		return value("scope") == "global"
	default:
		return false
	}
}

// unboundMemoryClient loads gateway credentials only when a memory tool is called.
func unboundMemoryClient(ctx context.Context) (*gatewayclient.Client, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	path, err := config.DefaultClientPath()
	if err != nil {
		return nil, err
	}
	if err = config.LoadClient(path); err != nil {
		return nil, fmt.Errorf("load memory gateway configuration: %w", err)
	}
	settings := config.Get()
	client, _, err := gatewayclient.NewForProfile(settings.GatewayEndpoint, settings.EnrolledProfile, os.Getenv(settings.APIKeyEnv))
	if err != nil {
		return nil, err
	}
	return client, nil
}

// unboundMemoryGateway resolves the checkout's exact canonical origin.
func unboundMemoryGateway(ctx context.Context, directory string) (*gatewayclient.Client, string, error) {
	checkout, err := projectid.ResolveCheckout(ctx, directory)
	if err != nil {
		return nil, "", fmt.Errorf("memory tools require a Git checkout with a configured origin: %w", err)
	}
	if checkout.Upstream == "" {
		return nil, "", fmt.Errorf("memory tools require a Git checkout with a configured origin")
	}
	client, err := unboundMemoryClient(ctx)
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
