package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"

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

func callCodeRefs(ctx context.Context, checkout tools.CheckoutTools, client tools.IndexGateway, project, directory string, raw json.RawMessage) storage.ToolResult {
	var args struct {
		Resource *string `json:"resource"`
	}
	if err := json.Unmarshal(raw, &args); err != nil || args.Resource == nil {
		return bundledToolError("resource is required")
	}
	resource := *args.Resource
	output, err := checkout.Graph(ctx, client, project, directory, resource, tools.GraphOptions{Relation: "calls", Direction: "both", Depth: 1, Limit: 100})
	if err != nil {
		return bundledToolError(err.Error())
	}
	return storage.ToolResult{Content: []storage.ToolText{{Type: "text", Text: output}}}
}

func callCodeSearch(ctx context.Context, checkout tools.CheckoutTools, client tools.IndexGateway, project string, directory string, spec bundledToolSpec, raw json.RawMessage) (storage.ToolResult, error) {
	args, err := toolArguments(spec, raw)
	if err != nil {
		return bundledToolError(err.Error()), nil
	}
	kind := args["type"]
	if kind != "" && kind != "symbol" && kind != "file" && kind != "knowledge" && kind != "all" {
		return bundledToolError(fmt.Sprintf("search type %q is not supported", kind)), nil
	}
	limit := 20
	if args["limit"] != "" {
		limit, err = strconv.Atoi(args["limit"])
		if err != nil || limit < 0 {
			return bundledToolError("search limit must be a nonnegative integer"), nil
		}
	}
	output, err := checkout.Search(ctx, client, project, directory, args["query"], tools.SearchOptions{Type: kind, Limit: limit})
	if err != nil {
		return bundledToolError(err.Error()), nil
	}
	return storage.ToolResult{Content: []storage.ToolText{{Type: "text", Text: output}}}, nil
}

func callCheckoutTool(ctx context.Context, checkout tools.CheckoutTools, client tools.IndexGateway, project, directory string, spec bundledToolSpec, raw json.RawMessage) storage.ToolResult {
	args, err := toolArguments(spec, raw)
	if err != nil {
		return bundledToolError(err.Error())
	}
	var output string
	switch spec.Name {
	case "code_read":
		output, err = tools.Read(ctx, directory, args["file"], args["lines"])
	case "code_symbols":
		output, err = tools.Symbols(ctx, directory, args["file"], "")
	case "code_symbol":
		if file := args["file"]; file != "" {
			output, err = tools.Symbol(ctx, directory, args["name"], file, "")
		} else {
			output, err = checkout.SymbolLookup(ctx, client, project, directory, args["name"], "")
		}
	case "doc_outline":
		output, err = tools.Outline(ctx, directory, args["file"])
	case "doc_section":
		output, err = tools.Section(ctx, directory, args["file"], args["section"])
	}
	if err != nil {
		return bundledToolError(err.Error())
	}
	if spec.Name == "code_read" || spec.Name == "code_symbols" || (spec.Name == "code_symbol" && args["file"] != "") {
		checkout.ObserveKnowledgePaths(ctx, client, project, directory, []string{args["file"]})
	}
	return storage.ToolResult{Content: []storage.ToolText{{Type: "text", Text: output}}}
}
