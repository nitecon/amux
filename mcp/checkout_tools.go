package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/tools"
)

func isCheckoutTool(name string) bool {
	return name == "code_read" || name == "code_symbols" || name == "code_symbol" || name == "doc_outline" || name == "doc_section"
}

var knowledgeRefsTool = storage.TaskTool{
	Name: "knowledge_refs", Description: "Return callers and callees for an indexed symbol.",
	InputSchema: json.RawMessage(`{"$schema":"https://json-schema.org/draft/2020-12/schema","properties":{"resource":{"description":"Canonical URI, exact title, or external identifier","type":"string"}},"required":["resource"],"title":"KnowledgeResourceParams","type":"object"}`),
}

func callCodeRefs(ctx context.Context, client *gatewayclient.Client, project, directory string, raw json.RawMessage) storage.ToolResult {
	var args struct {
		Resource *string `json:"resource"`
	}
	if err := json.Unmarshal(raw, &args); err != nil || args.Resource == nil {
		return bundledToolError("resource is required")
	}
	resource := *args.Resource
	if !strings.HasPrefix(resource, "repo://") && !strings.HasPrefix(resource, "symbol://") {
		return bundledToolError("authored knowledge and name lookup require the agent-tools helper")
	}
	output, err := tools.Graph(ctx, client, project, directory, resource, tools.GraphOptions{Relation: "calls", Direction: "both", Depth: 1, Limit: 100})
	if err != nil {
		return bundledToolError(err.Error())
	}
	return storage.ToolResult{Content: []storage.ToolText{{Type: "text", Text: output}}}
}

func callCodeGraph(ctx context.Context, client *gatewayclient.Client, project string, runner bundledToolRunner, spec bundledToolSpec, raw json.RawMessage) (storage.ToolResult, error) {
	var supplied map[string]json.RawMessage
	if err := json.Unmarshal(raw, &supplied); err != nil || supplied == nil {
		return bundledToolError("arguments must be an object"), nil
	}
	for name := range supplied {
		if name != "resource" && name != "relation" && name != "depth" && name != "direction" && name != "limit" {
			return bundledToolError("unknown argument: " + name), nil
		}
	}
	args, err := toolArguments(spec, raw)
	if err != nil {
		return bundledToolError(err.Error()), nil
	}
	resource := args["resource"]
	if !strings.HasPrefix(resource, "repo://") && !strings.HasPrefix(resource, "symbol://") {
		if _, ok := runner.binaryPath(spec.Binary); !ok {
			return bundledToolError("authored knowledge and name lookup require the agent-tools helper"), nil
		}
		return runner.Call(ctx, spec.Name, raw)
	}
	options := tools.GraphOptions{Relation: args["relation"], Direction: args["direction"], Depth: 1, Limit: 20}
	if value := args["depth"]; value != "" {
		options.Depth, err = strconv.Atoi(value)
		if err != nil || options.Depth < 0 {
			return bundledToolError("graph depth must be a nonnegative integer"), nil
		}
	}
	if value := args["limit"]; value != "" {
		options.Limit, err = strconv.Atoi(value)
		if err != nil || options.Limit < 0 {
			return bundledToolError("graph limit must be a nonnegative integer"), nil
		}
	}
	output, err := tools.Graph(ctx, client, project, runner.workingDirectory(), resource, options)
	if err != nil {
		return bundledToolError(err.Error()), nil
	}
	return storage.ToolResult{Content: []storage.ToolText{{Type: "text", Text: output}}}, nil
}

func callCodeSearch(ctx context.Context, client *gatewayclient.Client, project string, runner bundledToolRunner, spec bundledToolSpec, raw json.RawMessage) (storage.ToolResult, error) {
	args, err := toolArguments(spec, raw)
	if err != nil {
		return bundledToolError(err.Error()), nil
	}
	kind := args["type"]
	if kind == "knowledge" || kind == "all" {
		if _, ok := runner.binaryPath(spec.Binary); !ok {
			return bundledToolError("knowledge and all searches require the agent-tools helper"), nil
		}
		return runner.Call(ctx, spec.Name, raw)
	}
	if kind != "" && kind != "symbol" && kind != "file" {
		return bundledToolError(fmt.Sprintf("search type %q is not supported", kind)), nil
	}
	limit := 20
	if args["limit"] != "" {
		limit, err = strconv.Atoi(args["limit"])
		if err != nil || limit < 0 {
			return bundledToolError("search limit must be a nonnegative integer"), nil
		}
	}
	output, err := tools.Search(ctx, client, project, runner.workingDirectory(), args["query"], tools.SearchOptions{Type: kind, Limit: limit})
	if err != nil {
		return bundledToolError(err.Error()), nil
	}
	return storage.ToolResult{Content: []storage.ToolText{{Type: "text", Text: output}}}, nil
}

func callCheckoutTool(ctx context.Context, client *gatewayclient.Client, project, directory string, spec bundledToolSpec, raw json.RawMessage) storage.ToolResult {
	args, err := toolArguments(spec, raw)
	if err != nil {
		return bundledToolError(err.Error())
	}
	var output string
	switch spec.Name {
	case "code_read":
		output, err = tools.Read(ctx, directory, args["file"], args["lines"])
	case "code_symbols":
		output, err = tools.Symbols(ctx, directory, args["file"])
	case "code_symbol":
		if file := args["file"]; file != "" {
			output, err = tools.Symbol(ctx, directory, args["name"], file)
		} else if client == nil {
			return bundledToolError("code_symbol requires file when MCP is not gateway-bound")
		} else {
			output, err = tools.SymbolLookup(ctx, client, project, directory, args["name"])
		}
	case "doc_outline":
		output, err = tools.Outline(ctx, directory, args["file"])
	case "doc_section":
		output, err = tools.Section(ctx, directory, args["file"], args["section"])
	}
	if err != nil {
		return bundledToolError(err.Error())
	}
	return storage.ToolResult{Content: []storage.ToolText{{Type: "text", Text: output}}}
}
