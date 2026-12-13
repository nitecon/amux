package mcp

import (
	"context"
	"encoding/json"
	"fmt"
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

func memoryRetrievalArgs(queryName, queryDescription string, defaultLimit int) []bundledArg {
	return []bundledArg{
		{Name: queryName, Description: queryDescription, Required: true},
		{Name: "limit", Description: fmt.Sprintf("Maximum results (default %d)", defaultLimit), Flag: "--limit", Kind: bundledOption, JSONTypes: []string{"string", "integer", "null"}},
		{Name: "only", Description: "Hard-filter results to this project within the selected gateway corpus", Flag: "--only", Kind: bundledOption, JSONTypes: []string{"string", "null"}},
		{Name: "no_project_boost", Description: "Disable current-project and global score boosts", Flag: "--no-project-boost", Kind: bundledOption, JSONTypes: []string{"string", "boolean", "null"}},
		{Name: "graph_depth", Description: "Graph neighbor depth (default 1; 0 disables; effective maximum 2)", Flag: "--graph-depth", Kind: bundledOption, JSONTypes: []string{"string", "integer", "null"}},
		{Name: "concept_type", Description: "Filter by concept type", Flag: "--concept-type", Kind: bundledOption, JSONTypes: []string{"string", "null"}},
		{Name: "tag", Description: "Filter by tag", Flag: "--tag", Kind: bundledOption, JSONTypes: []string{"string", "null"}},
	}
}

func memoryRetrievalRequest(args map[string]string, queryName string, defaultLimit int) (memory.RetrievalRequest, error) {
	request := memory.RetrievalRequest{Query: args[queryName], Limit: defaultLimit, OnlyProject: args["only"], ConceptType: args["concept_type"], Tag: args["tag"]}
	if raw := args["limit"]; raw != "" {
		limit, err := strconv.Atoi(raw)
		if err != nil {
			return memory.RetrievalRequest{}, fmt.Errorf("limit must be an integer between 0 and 100")
		}
		if limit != 0 {
			request.Limit = limit
		}
	}
	if raw := args["no_project_boost"]; raw != "" {
		value, err := strconv.ParseBool(raw)
		if err != nil {
			return memory.RetrievalRequest{}, fmt.Errorf("no_project_boost must be boolean")
		}
		request.NoProjectBoost = value
	}
	if raw := args["graph_depth"]; raw != "" {
		depth, err := strconv.Atoi(raw)
		if err != nil {
			return memory.RetrievalRequest{}, fmt.Errorf("graph_depth must be an integer")
		}
		request.GraphDepth = &depth
	}
	if err := memory.ValidateRetrievalRequest(request); err != nil {
		return memory.RetrievalRequest{}, err
	}
	return request, nil
}

// callNativeMemory serves the gateway memory tools. A store that names no
// descriptive agent records the session's provider, so recall can filter by it.
func callNativeMemory(ctx context.Context, client *gatewayclient.Client, project, provider, name string, raw json.RawMessage) storage.ToolResult {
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
	if args["scope"] != "" {
		project, err = extraScope(project, args["scope"])
		if err != nil {
			return bundledToolError(err.Error())
		}
	}
	var output any
	var partial bool
	switch name {
	case "memory_search":
		request, requestErr := memoryRetrievalRequest(args, "query", 10)
		if requestErr != nil {
			return bundledToolError(requestErr.Error())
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
		var items []memory.LookupResult
		var err error
		if args["scope"] != "" {
			items, err = memory.GetScopedCurrentIDs(ctx, client, project, strings.Fields(args["ids"]))
		} else {
			items, err = memory.GetCurrentIDs(ctx, client, strings.Fields(args["ids"]))
		}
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
		var source struct {
			Agent      *string `json:"agent"`
			SourceFile *string `json:"source_file"`
		}
		if err := json.Unmarshal(raw, &source); err != nil {
			return bundledToolError(err.Error())
		}
		if source.Agent == nil && provider != "" {
			source.Agent = &provider
		}
		output, err = memory.StoreCurrent(ctx, client, project, memory.StoreRequest{Content: args["content"], MemoryType: args["memory_type"], Tags: tags, Agent: source.Agent, SourceFile: source.SourceFile})
	case "memory_update":
		var id string
		if args["scope"] != "" {
			var resolveErr error
			id, resolveErr = extraMemoryID(ctx, client, project, args["id"])
			if resolveErr != nil {
				return bundledToolError(resolveErr.Error())
			}
		} else {
			items, resolveErr := memory.ResolveCurrentIDs(ctx, client, []string{args["id"]})
			if resolveErr != nil {
				return bundledToolError(resolveErr.Error())
			}
			if items[0].Error != "" {
				return bundledToolError(items[0].Error)
			}
			id, project = items[0].Memory.ID, items[0].Memory.ProjectIdent
		}
		// Read the optional fields from the request itself: a supplied empty
		// string is a value here, as it is for the CLI flags.
		var fields struct {
			Content    *string `json:"content"`
			MemoryType *string `json:"memory_type"`
			Tags       *string `json:"tags"`
		}
		if err := json.Unmarshal(raw, &fields); err != nil {
			return bundledToolError(err.Error())
		}
		var tags *[]string
		if fields.Tags != nil {
			parsed := memoryTags(*fields.Tags)
			tags = &parsed
		}
		output, err = memory.UpdateCurrent(ctx, client, project, id, fields.Content, fields.MemoryType, tags)
	}
	if err != nil {
		return memoryToolError(output, err)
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
