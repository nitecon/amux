package mcp

import (
	"context"
	"encoding/json"

	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/storage"
)

var memoryProjectsTool = storage.TaskTool{Name: "memory_projects", Description: "List current gateway memory projects and counts; mark the bound project with *.", InputSchema: json.RawMessage(`{"properties":{},"type":"object"}`)}

func callMemoryProjects(ctx context.Context, c *gatewayclient.Client, project string) storage.ToolResult {
	result, err := c.MemoryProjects(ctx)
	if err != nil {
		return bundledToolError(err.Error())
	}
	if result == nil {
		return bundledToolError("invalid gateway memory project response")
	}
	return storage.ToolResult{Content: []storage.ToolText{{Type: "text", Text: memory.RenderProjects(result.Projects, project)}}}
}
