package tools

import (
	"context"
	"errors"
	"fmt"
	"github.com/google/uuid"
	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/worker/identity/agent"
	"github.com/nitecon/amux/worktrees"
	"os"
)

func envOrigin() agent.Origin {
	return agent.Origin{SessionID: os.Getenv("AMUX_AGENT_SESSION_ID"), InstanceID: os.Getenv("AMUX_AGENT_INSTANCE_ID"), Provider: os.Getenv("AMUX_AGENT_PROVIDER"), OS: os.Getenv("AMUX_AGENT_OS")}
}

// BoundCaller returns the native worker binding of this process and the
// conversation it runs in. The origin is nil in a plain terminal, where the
// gateway attributes requests to the human caller.
func BoundCaller() (*agent.Origin, string) {
	origin := envOrigin()
	normalized, err := agent.NormalizeOrigin(&origin)
	if err != nil || normalized.SessionID == uuid.Nil.String() || normalized.InstanceID == uuid.Nil.String() {
		return nil, ""
	}
	return normalized, os.Getenv("AMUX_AGENT_CONVERSATION_ID")
}

// NativeSessionContext selects the gateway project through the shared resolver
// and reads the optional native binding. Project resolution never substitutes
// for the worker identity.
func NativeSessionContext(ctx context.Context, project, agentID string, requireBinding bool) (string, *agent.Origin, error) {
	boundProject := projectid.NormalizeIdent(os.Getenv("AMUX_GATEWAY_PROJECT"))
	project, err := worktrees.ResolveProject(ctx, project)
	if err != nil {
		return "", nil, err
	}
	origin := envOrigin()
	if origin == (agent.Origin{}) && !requireBinding && agentID == "" {
		return project, nil, nil
	}
	normalized, err := agent.NormalizeOrigin(&origin)
	if err != nil || normalized.SessionID == uuid.Nil.String() || normalized.InstanceID == uuid.Nil.String() {
		if !requireBinding && agentID == "" {
			return project, nil, nil
		}
		return "", nil, fmt.Errorf("native worker identity is required; run this command in a bound Amux worker")
	}
	if agentID != "" {
		id, err := uuid.Parse(agentID)
		if err != nil || id.String() != normalized.SessionID {
			return "", nil, fmt.Errorf("--agent-id must match the bound native session")
		}
	}
	if requireBinding && boundProject != "" && project != boundProject {
		return "", nil, fmt.Errorf("project does not match the bound Amux worker")
	}
	if requireBinding && boundProject == "" {
		return "", nil, fmt.Errorf("bound Amux worker project is required; run this command inside a worker")
	}
	return project, normalized, nil
}

// OptionalProject selects the gateway project for commands that also work on a
// local snapshot. It returns an empty project when none is selected.
func OptionalProject(ctx context.Context, explicit string) (string, error) {
	project, err := worktrees.ResolveProject(ctx, explicit)
	if errors.Is(err, worktrees.ErrNoProject) {
		return "", nil
	}
	return project, err
}
