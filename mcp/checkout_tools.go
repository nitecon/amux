package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"

	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/tools"
)

func isCheckoutTool(name string) bool {
	return name == "code_read" || name == "code_symbols" || name == "code_symbol" || name == "doc_outline" || name == "doc_section"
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
	projects, err := client.Projects(ctx)
	if err != nil {
		return bundledToolError(fmt.Sprintf("load selected project: %v", err)), nil
	}
	var selected *storage.Project
	for i := range projects {
		if projects[i].Ident == project {
			if selected != nil {
				return bundledToolError(fmt.Sprintf("selected project %q is ambiguous", project)), nil
			}
			selected = &projects[i].Project
		}
	}
	if selected == nil {
		return bundledToolError(fmt.Sprintf("selected project %q was not found", project)), nil
	}
	if selected.Kind == "adhoc" && selected.CanonicalRemote == nil {
		if _, ok := runner.binaryPath(spec.Binary); !ok {
			return bundledToolError("ad hoc project search requires the agent-tools helper; native non-repository indexing is unavailable"), nil
		}
		return runner.Call(ctx, spec.Name, raw)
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
