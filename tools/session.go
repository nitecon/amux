package tools

import (
	"fmt"
	"github.com/google/uuid"
	"github.com/nitecon/amux/identity/agent"
	projectid "github.com/nitecon/amux/identity/project"
	"os"
)

// NativeSessionContext selects an explicit gateway project and optional native binding.
func NativeSessionContext(project, agentID string, requireBinding bool) (string, *agent.Origin, error) {
	boundProject := projectid.NormalizeIdent(os.Getenv("AMUX_GATEWAY_PROJECT"))
	project = projectid.NormalizeIdent(project)
	if project == "" {
		project = boundProject
	}
	if project == "" {
		return "", nil, fmt.Errorf("select a project with --project or run inside a bound Amux worker")
	}
	origin := agent.Origin{SessionID: os.Getenv("AMUX_AGENT_SESSION_ID"), InstanceID: os.Getenv("AMUX_AGENT_INSTANCE_ID"), Provider: os.Getenv("AMUX_AGENT_PROVIDER"), OS: os.Getenv("AMUX_AGENT_OS")}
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
