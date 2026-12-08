package mcp

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/tools"
)

const textRegexLimits = "Nested classes and set-operation classes, some negated Unicode classes inside a class, and Unicode word boundaries on non-ASCII text are unsupported. Stdin is unavailable."

var textTools = []storage.TaskTool{
	{Name: "grep", Description: "Search selected checkout text. No matches are not an MCP error. " + textRegexLimits, InputSchema: json.RawMessage(`{"type":"object","properties":{"pattern":{"type":"string"},"pattern_file":{"type":"string"},"paths":{"type":"array","items":{"type":"string"}},"include":{"type":"array","items":{"type":"string"}},"exclude":{"type":"array","items":{"type":"string"}},"fixed":{"type":"boolean"},"ignore_case":{"type":"boolean"},"count":{"type":"boolean"},"files_with_matches":{"type":"boolean"},"files_without_match":{"type":"boolean"},"paths_only":{"type":"boolean"},"null":{"type":"boolean"},"before":{"type":"integer","minimum":0},"after":{"type":"integer","minimum":0},"limit":{"type":"integer","minimum":1},"skip":{"type":"integer","minimum":0}}}`)},
	{Name: "sed", Description: "Preview selected checkout substitutions; write only when write=true. Use lines or print for read-only selection. " + textRegexLimits, InputSchema: json.RawMessage(`{"type":"object","properties":{"expression":{"type":"string"},"pattern":{"type":"string"},"replacement":{"type":"string"},"pattern_file":{"type":"string"},"replacement_file":{"type":"string"},"paths":{"type":"array","items":{"type":"string"}},"include":{"type":"array","items":{"type":"string"}},"exclude":{"type":"array","items":{"type":"string"}},"fixed":{"type":"boolean"},"ignore_case":{"type":"boolean"},"global":{"type":"boolean"},"write":{"type":"boolean"},"line":{"type":"string"},"lines":{"type":"string"},"print":{"type":"string"},"limit":{"type":"integer","minimum":1},"skip":{"type":"integer","minimum":0}}}`)},
}

type textArgs struct {
	PatternStdin      bool     `json:"pattern_stdin"`
	ReplacementStdin  bool     `json:"replacement_stdin"`
	Stdin             bool     `json:"stdin"`
	Pattern           *string  `json:"pattern"`
	PatternFile       *string  `json:"pattern_file"`
	Replacement       *string  `json:"replacement"`
	ReplacementFile   *string  `json:"replacement_file"`
	Expression        *string  `json:"expression"`
	Lines             *string  `json:"lines"`
	Print             *string  `json:"print"`
	Paths             []string `json:"paths"`
	Include           []string `json:"include"`
	Exclude           []string `json:"exclude"`
	Fixed             bool     `json:"fixed"`
	IgnoreCase        bool     `json:"ignore_case"`
	Global            bool     `json:"global"`
	Write             bool     `json:"write"`
	Line              string   `json:"line"`
	Count             bool     `json:"count"`
	FilesWithMatches  bool     `json:"files_with_matches"`
	FilesWithoutMatch bool     `json:"files_without_match"`
	PathsOnly         bool     `json:"paths_only"`
	Null              bool     `json:"null"`
	Before            int      `json:"before"`
	After             int      `json:"after"`
	Limit             *int     `json:"limit"`
	Skip              int      `json:"skip"`
}

func callTextTool(ctx context.Context, gateway tools.IndexGateway, project, directory, name string, raw json.RawMessage) storage.ToolResult {
	var a textArgs
	if err := filesystemArguments(raw, &a); err != nil {
		return bundledToolError(err.Error())
	}
	if a.Stdin || a.PatternStdin || a.ReplacementStdin {
		return bundledToolError("stdin is unavailable over MCP; provide text or select checkout files instead")
	}
	for _, p := range a.Paths {
		if p == "-" {
			return bundledToolError("stdin is unavailable over MCP; select checkout files instead")
		}
	}
	limit := 1000
	if a.Limit != nil {
		limit = *a.Limit
	}
	targets := tools.TextTargets{Paths: a.Paths, Include: a.Include, Exclude: a.Exclude, Limit: limit, Skip: a.Skip}
	payload := func(value, file *string, label string) (string, error) {
		if (value == nil) == (file == nil) {
			return "", fmt.Errorf("provide exactly one of %s and %s_file", label, label)
		}
		if file != nil {
			if *file == "-" {
				return "", fmt.Errorf("stdin is unavailable over MCP")
			}
			return tools.TextPayload(ctx, directory, *file)
		}
		return *value, nil
	}
	var result tools.TextResult
	var err error
	switch name {
	case "grep":
		var pattern string
		pattern, err = payload(a.Pattern, a.PatternFile, "pattern")
		if err == nil {
			result, err = tools.Grep(ctx, directory, pattern, tools.GrepOptions{TextTargets: targets, Fixed: a.Fixed, IgnoreCase: a.IgnoreCase, Count: a.Count, FilesWithMatches: a.FilesWithMatches, FilesWithoutMatch: a.FilesWithoutMatch, PathsOnly: a.PathsOnly, Null: a.Null, Before: a.Before, After: a.After})
		}
	case "sed":
		if a.Lines != nil || a.Print != nil {
			if a.Lines != nil && a.Print != nil || a.Expression != nil || a.Pattern != nil || a.PatternFile != nil || a.Replacement != nil || a.ReplacementFile != nil || a.Write || a.Fixed || a.IgnoreCase || a.Global || a.Line != "" || len(a.Include) > 0 || len(a.Exclude) > 0 || a.Limit != nil || a.Skip != 0 {
				err = fmt.Errorf("read-only lines and print cannot be combined with substitution options")
				break
			}
			if a.Lines != nil {
				result, err = tools.SedRead(ctx, directory, a.Paths, *a.Lines)
			} else {
				result, err = tools.SedPrint(ctx, directory, a.Paths, *a.Print)
			}
			break
		}
		var pattern, replacement string
		global, ignoreCase := a.Global, a.IgnoreCase
		if a.Expression != nil {
			if a.Pattern != nil || a.PatternFile != nil || a.Replacement != nil || a.ReplacementFile != nil || a.Fixed {
				err = fmt.Errorf("expression cannot be combined with pattern, replacement, or fixed")
				break
			}
			var expressionGlobal, expressionIgnoreCase bool
			pattern, replacement, expressionGlobal, expressionIgnoreCase, err = tools.ParseSedExpression(*a.Expression)
			global = global || expressionGlobal
			ignoreCase = ignoreCase || expressionIgnoreCase
		} else {
			pattern, err = payload(a.Pattern, a.PatternFile, "pattern")
			if err == nil {
				replacement, err = payload(a.Replacement, a.ReplacementFile, "replacement")
			}
		}
		if err == nil {
			result, err = tools.Sed(ctx, directory, pattern, replacement, tools.SedOptions{TextTargets: targets, Fixed: a.Fixed, IgnoreCase: ignoreCase, Global: global, Write: a.Write, Line: a.Line})
		}
	default:
		err = fmt.Errorf("unknown text tool: %s", name)
	}
	if err != nil {
		return bundledToolError(err.Error())
	}
	if name == "grep" {
		tools.ObserveKnowledgePaths(ctx, gateway, project, directory, result.AccessPaths)
	}
	// Exit 1 is the ordinary no-match outcome. Partial operations retain their
	// output while reporting an MCP error.
	return storage.ToolResult{Content: []storage.ToolText{{Type: "text", Text: result.Output}}, IsError: result.ExitCode > 1}
}
