package mcp

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/storage"
)

func isNativeMemoryTool(name string) bool {
	switch name {
	case "memory_search", "memory_get", "memory_store", "memory_update":
		return true
	default:
		return false
	}
}

func callNativeMemory(ctx context.Context, client *gatewayclient.Client, project, name string, raw json.RawMessage) storage.ToolResult {
	var spec bundledToolSpec
	for _, candidate := range bundledToolCatalog {
		if candidate.Name == name {
			spec = candidate
			break
		}
	}
	args, err := toolArguments(spec, raw)
	if err != nil {
		return bundledToolError(err.Error())
	}
	var output any
	var partial bool
	switch name {
	case "memory_search":
		request := memory.RetrievalRequest{Query: args["query"]}
		if limit := args["limit"]; limit != "" {
			request.Limit, err = strconv.Atoi(limit)
			if err != nil {
				return bundledToolError("limit must be an integer between 0 and 100")
			}
		}
		response, searchErr := client.RetrieveMemories(ctx, project, request)
		err = searchErr
		if response != nil {
			for i := range response.Results {
				response.Results[i].Memory = memory.RecallRecord(response.Results[i].Memory)
			}
		}
		output = response
	case "memory_get":
		items, err := memory.GetCurrentIDs(ctx, client, strings.Fields(args["ids"]))
		if err != nil {
			return bundledToolError(err.Error())
		}
		for i := range items {
			partial = partial || items[i].Error != ""
			if items[i].Memory != nil {
				record := memory.RecallRecord(*items[i].Memory)
				items[i].Memory = &record
			}
		}
		output = items
	case "memory_store":
		scope := args["scope"]
		if scope == "" {
			scope = "project"
		}
		switch scope {
		case "project":
		case "global":
			project = memory.GlobalScopeIdent
		default:
			return bundledToolError("scope must be project or global")
		}
		tags := memoryTags(args["tags"])
		output, err = memory.StoreCurrent(ctx, client, project, args["content"], args["memory_type"], tags)
	case "memory_update":
		items, resolveErr := memory.ResolveCurrentIDs(ctx, client, []string{args["id"]})
		if resolveErr != nil {
			return bundledToolError(resolveErr.Error())
		}
		if items[0].Error != "" {
			return bundledToolError(items[0].Error)
		}
		content := args["content"]
		var tags *[]string
		if value, ok := args["tags"]; ok {
			parsed := memoryTags(value)
			tags = &parsed
		}
		output, err = memory.UpdateCurrent(ctx, client, items[0].Memory.ProjectIdent, items[0].Memory.ID, &content, nil, tags)
	}
	if err != nil {
		if receipt, ok := output.(memory.PushResult); ok && (receipt.Action != "" || receipt.Conflict != nil || receipt.Error != nil) {
			encoded, marshalErr := json.Marshal(struct {
				Error  string            `json:"error"`
				Result memory.PushResult `json:"result"`
			}{Error: err.Error(), Result: receipt})
			if marshalErr == nil {
				return storage.ToolResult{IsError: true, Content: []storage.ToolText{{Type: "text", Text: string(encoded)}}}
			}
		}
		return bundledToolError(err.Error())
	}
	encoded, err := json.Marshal(output)
	if err != nil {
		return bundledToolError(err.Error())
	}
	return storage.ToolResult{IsError: partial, Content: []storage.ToolText{{Type: "text", Text: string(encoded)}}}
}

func memoryTags(value string) []string {
	var tags []string
	for _, tag := range strings.Split(value, ",") {
		if tag = strings.TrimSpace(tag); tag != "" {
			tags = append(tags, tag)
		}
	}
	return tags
}
