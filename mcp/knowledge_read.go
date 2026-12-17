package mcp

import (
	"context"
	"encoding/json"
	"strconv"

	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/tools"
)

func callNativeKnowledge(ctx context.Context, checkout tools.CheckoutTools, client tools.IndexGateway, project, directory string, spec bundledToolSpec, raw json.RawMessage) storage.ToolResult {
	if spec.Name == "knowledge_graph" {
		var supplied map[string]json.RawMessage
		if err := json.Unmarshal(raw, &supplied); err != nil || supplied == nil {
			return bundledToolError("arguments must be an object")
		}
		for name := range supplied {
			if name != "resource" && name != "relation" && name != "depth" && name != "direction" && name != "limit" {
				return bundledToolError("unknown argument: " + name)
			}
		}
	}
	args, err := toolArguments(spec, raw)
	if err != nil {
		return bundledToolError(err.Error())
	}
	options := tools.GraphOptions{Relation: args["relation"], Direction: args["direction"], Depth: 1, Limit: 20}
	if value := args["depth"]; value != "" {
		options.Depth, err = strconv.Atoi(value)
		if err != nil || options.Depth < 0 {
			return bundledToolError("graph depth must be a nonnegative integer")
		}
	}
	if value := args["limit"]; value != "" {
		options.Limit, err = strconv.Atoi(value)
		if err != nil || options.Limit < 0 {
			return bundledToolError("graph limit must be a nonnegative integer")
		}
	}
	snapshot, err := checkout.LoadKnowledgeSnapshot(ctx, client, project, directory, nil)
	if err != nil {
		return bundledToolError(err.Error())
	}
	var output string
	if spec.Name == "knowledge_get" {
		output, err = snapshot.Card(ctx, args["resource"])
	} else {
		output, err = snapshot.Graph(ctx, args["resource"], options)
	}
	if err != nil {
		return bundledToolError(err.Error())
	}
	return storage.ToolResult{Content: []storage.ToolText{{Type: "text", Text: output}}}
}

func callNativeKnowledgeDocument(ctx context.Context, checkout tools.CheckoutTools, client tools.IndexGateway, project, directory string, spec bundledToolSpec, raw json.RawMessage) storage.ToolResult {
	args, err := toolArguments(spec, raw)
	if err != nil {
		return bundledToolError(err.Error())
	}
	snapshot, err := checkout.LoadKnowledgeSnapshot(ctx, client, project, directory, nil)
	if err != nil {
		return bundledToolError(err.Error())
	}
	var output string
	switch spec.Name {
	case "code_read":
		output, err = snapshot.ReadDocument(ctx, args["file"], args["lines"])
	case "doc_outline":
		output, err = snapshot.OutlineDocument(ctx, args["file"])
	case "doc_section":
		output, err = snapshot.SectionDocument(ctx, args["file"], args["section"])
	}
	if err != nil {
		return bundledToolError(err.Error())
	}
	return storage.ToolResult{Content: []storage.ToolText{{Type: "text", Text: output}}}
}
