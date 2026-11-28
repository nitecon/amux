package mcp

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/nitecon/amux/gatewayclient"
	"github.com/nitecon/amux/identity/agent"
	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
)

var taskRoutingMCPTools = []storage.TaskTool{
	{Name: "agent_identity", Description: "Read this worker's current Amux name, hostname, OS, architecture, provider, session, and execution instance.", InputSchema: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`)},
	{Name: "task_agents", Description: "List live agent names, providers, and session IDs for this project. Optionally filter by OS.", InputSchema: json.RawMessage(`{"type":"object","properties":{"os":{"type":"string","enum":["linux","macos","windows"]}},"additionalProperties":false}`)},
	{Name: "task_reassign", Description: "Preview a handoff to another live agent and verify the published commit. Confirm by returning the preview as handoff with proof.confirmed set to true.", InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","description":"Assigned task UUID"},"recipient_session_id":{"type":"string","description":"Recipient agent or session UUID from task_agents"},"instructions":{"type":"string","description":"Instructions for the successor"},"handoff":{"type":"object","description":"Unmodified preview with proof.confirmed set to true","required":["target","proof"],"properties":{"target":{"type":"object"},"proof":{"type":"object"}}}},"required":["id"],"oneOf":[{"required":["recipient_session_id"]},{"required":["handoff"]}],"additionalProperties":false}`)},
}

func callTaskRoutingMCP(ctx context.Context, client *gatewayclient.Client, project, conversationID, localTask, directory string, actor agent.Origin, name string, args json.RawMessage) storage.ToolResult {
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
		Recipient    string                            `json:"recipient_session_id"`
		Instructions string                            `json:"instructions"`
		Handoff      *gatewayclient.TaskHandoffRequest `json:"handoff"`
	}
	if err := json.Unmarshal(args, &request); err != nil {
		return localGatewayToolResult(nil, err)
	}
	if localTask == "" {
		chat, err := client.Conversation(ctx, project, conversationID)
		if err != nil {
			return localGatewayToolResult(nil, err)
		}
		if chat.Owner != actor && request.Handoff == nil {
			return localGatewayToolResult(nil, storage.ErrTaskOwnership)
		}
		localTask = chat.TaskID
	}
	if localTask == "" || request.ID != localTask {
		return localGatewayToolResult(nil, fmt.Errorf("reassignment must target the task bound to this conversation"))
	}
	if request.Handoff == nil {
		preview, err := client.PreviewTaskHandoff(ctx, project, request.ID, request.Recipient, directory, request.Instructions, actor)
		if err != nil {
			return localGatewayToolResult(nil, err)
		}
		return localGatewayToolResult(json.Marshal(preview))
	}
	task, err := client.ConfirmTaskHandoff(ctx, project, request.ID, directory, *request.Handoff, actor)
	if err != nil {
		return localGatewayToolResult(nil, err)
	}
	return localGatewayToolResult(json.Marshal(task))
}
