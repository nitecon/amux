package mcp

import (
	"context"
	"encoding/json"

	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/storage"
)

var memoryProjectsTool = storage.TaskTool{Name: "memory_projects", Description: "List gateway memory projects and counts; JSON format includes scope revisions, including empty scopes.", InputSchema: json.RawMessage(`{"properties":{"format":{"type":"string","enum":["xml","json"]}},"type":"object","additionalProperties":false}`)}

func callMemoryProjects(ctx context.Context, c *gatewayclient.Client, project string, raw json.RawMessage) storage.ToolResult {
	var args map[string]json.RawMessage
	if err := json.Unmarshal(raw, &args); err != nil || args == nil {
		return bundledToolError("memory_projects arguments must be an object")
	}
	format := "xml"
	for key, value := range args {
		if key != "format" {
			return bundledToolError("unsupported argument: " + key)
		}
		if len(value) == 0 || value[0] != '"' || json.Unmarshal(value, &format) != nil || (format != "xml" && format != "json") {
			return bundledToolError("format must be xml or json")
		}
	}
	result, err := c.MemoryProjects(ctx)
	if err != nil {
		return bundledToolError(err.Error())
	}
	if result == nil {
		return bundledToolError("invalid gateway memory project response")
	}
	if format == "json" {
		return extraResult(result, nil)
	}
	return storage.ToolResult{Content: []storage.ToolText{{Type: "text", Text: memory.RenderProjects(result.Projects, project)}}}
}
