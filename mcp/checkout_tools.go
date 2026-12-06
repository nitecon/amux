package mcp

import (
	"context"
	"encoding/json"

	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/tools"
)

func isCheckoutTool(name string) bool {
	return name == "code_read" || name == "code_symbols" || name == "code_symbol" || name == "doc_outline" || name == "doc_section"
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
