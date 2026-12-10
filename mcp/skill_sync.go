package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/tools"
)

var skillSyncTools = []storage.TaskTool{
	{Name: "sync_push", Description: "Push a skill directory or Markdown skill, command, or agent to the global gateway catalog.", InputSchema: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"},"kind":{"type":"string"}},"required":["path","kind"]}`)},
	{Name: "sync_pull", Description: "Pull a gateway skill, command, or agent into a local directory.", InputSchema: json.RawMessage(`{"type":"object","properties":{"name":{"type":"string"},"destination":{"type":["string","null"]}},"required":["name"]}`)},
	{Name: "sync_list", Description: "List the global gateway skill catalog, optionally by kind.", InputSchema: json.RawMessage(`{"type":"object","properties":{"kind":{"type":["string","null"]}}}`)},
	{Name: "sync_delete", Description: "Delete a named resource from the global gateway catalog.", InputSchema: json.RawMessage(`{"type":"object","properties":{"name":{"type":"string"}},"required":["name"]}`)},
	{Name: "sync_all", Description: "Synchronize immediate skill directories and Markdown commands in the selected directory, plus the current user's ~/.agentic/agents or ~/.claude/agents directory, with the global gateway catalog.", InputSchema: json.RawMessage(`{"type":"object","properties":{"directory":{"type":["string","null"]}}}`)},
}

func isSkillSyncTool(name string) bool {
	for _, tool := range skillSyncTools {
		if tool.Name == name {
			return true
		}
	}
	return false
}
func callSkillSync(ctx context.Context, c *gatewayclient.Client, directory, name string, raw json.RawMessage) storage.ToolResult {
	var args struct{ Path, Kind, Name, Destination, Directory string }
	if err := filesystemArguments(raw, &args); err != nil {
		return bundledToolError(err.Error())
	}
	var output string
	var err error
	switch name {
	case "sync_push":
		if args.Path == "" || args.Kind == "" {
			return bundledToolError("path and kind are required")
		}
		output, err = tools.SyncPush(ctx, c, directory, args.Path, args.Kind)
	case "sync_pull":
		if args.Name == "" {
			return bundledToolError("name is required")
		}
		output, err = tools.SyncPull(ctx, c, directory, args.Name, args.Destination)
	case "sync_delete":
		if args.Name == "" {
			return bundledToolError("name is required")
		}
		err = tools.SyncDelete(ctx, c, args.Name)
		output = fmt.Sprintf("Deleted '%s'.", args.Name)
	case "sync_list":
		var items []storage.SkillMeta
		items, err = tools.SyncList(ctx, c, args.Kind)
		if err == nil {
			var b strings.Builder
			if len(items) == 0 {
				b.WriteString("No resources on gateway.")
			} else {
				fmt.Fprintf(&b, "%-30s %-8s %10s  %s\n", "NAME", "KIND", "SIZE", "CHECKSUM")
				for _, v := range items {
					sum := v.Checksum
					if len(sum) > 12 {
						sum = sum[:12]
					}
					fmt.Fprintf(&b, "%-30s %-8s %10d  %s\n", v.Name, v.Kind, v.Size, sum)
				}
			}
			output = b.String()
		}
	case "sync_all":
		output, err = tools.SyncAll(ctx, c, directory, args.Directory)
	}
	if err != nil {
		if output != "" {
			return bundledToolError(output + "\n" + err.Error())
		}
		return bundledToolError(err.Error())
	}
	return storage.ToolResult{Content: []storage.ToolText{{Type: "text", Text: output}}}
}
