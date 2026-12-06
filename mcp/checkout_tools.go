package mcp

import (
	"context"
	"encoding/json"

	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/tools"
)

func isCheckoutTool(name string) bool {
	return name == "code_read" || name == "code_symbols" || name == "doc_outline" || name == "doc_section"
}

func callCheckoutTool(ctx context.Context, directory string, spec bundledToolSpec, raw json.RawMessage) storage.ToolResult {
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
