package mcp

import (
	"context"
	"encoding/json"
	"fmt"

	gatewayclient "github.com/nitecon/amux/gateway/client"
	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker"
	"github.com/nitecon/amux/worker/identity/agent"
)

var taskRoutingMCPTools = []storage.TaskTool{
	{Name: "agent_identity", Description: "Read this worker's current Amux name, hostname, OS, architecture, provider, session, and execution instance.", InputSchema: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`)},
	{Name: "task_agents", Description: "List every machine that runs task agents for this project, busy machines included. Each entry has machine_id, hostname, os, providers (the agent providers available there), rank (1 is preferred for automatic assignment), max_task_agents, running_task_agents, free_task_agents and has_checkout (the machine has a checkout of this project). Use it to decide where OS-specific work can run and to pick machine_id and provider for task_reassign. Optionally filter by OS.", InputSchema: json.RawMessage(`{"type":"object","properties":{"os":{"type":"string","enum":["linux","macos","windows"]}},"additionalProperties":false}`)},
	{Name: "task_reassign", Description: "Preview a handoff to a machine and provider and verify the published commit. Confirm by returning the preview as handoff with proof.confirmed set to true. Confirmation is accepted pending completion of the current provider turn. Finish your reply promptly.", InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","description":"Assigned task UUID"},"machine_id":{"type":"string","description":"Recipient machine ID from task_agents"},"provider":{"type":"string","description":"Recipient provider from task_agents"},"instructions":{"type":"string","description":"Instructions for the successor"},"handoff":{"type":"object","description":"Unmodified preview with proof.confirmed set to true","required":["target","proof"],"properties":{"target":{"type":"object"},"proof":{"type":"object"}}}},"required":["id"],"oneOf":[{"required":["machine_id","provider"]},{"required":["handoff"]}],"additionalProperties":false}`)},
}

func callTaskRoutingMCP(ctx context.Context, client *gatewayclient.Client, binding worker.HandoffBinding, name string, args json.RawMessage) storage.ToolResult {
	project, directory, actor := binding.Project, binding.Directory, binding.Owner
	if name == "agent_identity" {
		identity := agent.Current(actor)
		if client.UsesEnrollment() {
			targets, err := client.Targets(ctx, project)
			if err != nil {
				return localGatewayToolResult(nil, err)
			}
			for _, target := range targets {
				if target.Agent != nil && target.Target.Origin == actor {
					identity.AgentID = target.Agent.ID
					identity.DisplayName = target.Agent.DisplayName
					break
				}
			}
			if identity.AgentID == "" {
				return localGatewayToolResult(nil, fmt.Errorf("gateway has no registered identity for this execution"))
			}
		}
		return localGatewayToolResult(json.Marshal(identity))
	}
	if name == "task_agents" {
		var request struct {
			OS string `json:"os"`
		}
		if err := json.Unmarshal(args, &request); err != nil {
			return localGatewayToolResult(nil, err)
		}
		checkout, err := projectid.ResolveCheckout(ctx, directory)
		if err != nil {
			return localGatewayToolResult(nil, err)
		}
		targets, err := client.TaskAgents(ctx, project, checkout.Upstream, request.OS)
		if err != nil {
			return localGatewayToolResult(nil, err)
		}
		return localGatewayToolResult(json.Marshal(targets))
	}
	var request struct {
		ID           string                            `json:"id"`
		MachineID    string                            `json:"machine_id"`
		Provider     string                            `json:"provider"`
		Instructions string                            `json:"instructions"`
		Handoff      *gatewayclient.TaskHandoffRequest `json:"handoff"`
	}
	if err := json.Unmarshal(args, &request); err != nil {
		return localGatewayToolResult(nil, err)
	}
	if request.Handoff == nil {
		chat, err := client.Conversation(ctx, project, binding.ConversationID)
		if err != nil {
			return localGatewayToolResult(nil, err)
		}
		if chat.ID != binding.ConversationID || chat.ProjectIdent != project || chat.Owner != actor {
			return localGatewayToolResult(nil, storage.ErrTaskOwnership)
		}
		if chat.TaskID == "" || request.ID != chat.TaskID {
			return localGatewayToolResult(nil, fmt.Errorf("reassignment must target the task bound to this conversation"))
		}
		preview, err := client.PreviewTaskHandoff(ctx, project, request.ID, storage.TaskMachineTarget{MachineID: request.MachineID, Provider: request.Provider}, directory, request.Instructions, actor)
		if err != nil {
			return localGatewayToolResult(nil, err)
		}
		return localGatewayToolResult(json.Marshal(preview))
	}
	if binding.RunID == "" {
		return localGatewayToolResult(nil, fmt.Errorf("handoff confirmation requires a managed Amux worker run"))
	}
	accepted, err := worker.StageTaskHandoff(ctx, client, binding, request.ID, *request.Handoff)
	if err != nil {
		return localGatewayToolResult(nil, err)
	}
	return localGatewayToolResult(json.Marshal(accepted))
}
