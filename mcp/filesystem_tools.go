package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/tools"
)

// These are additive native tools, separate from the pinned twelve-tool Amux
// compatibility catalog. Filesystem names and inputs follow agent-tools
// v2.0.0 MCP; okf_validate exposes its CLI bundle validation operation.
var filesystemTools = []storage.TaskTool{
	{Name: "tree", Description: "Show a directory tree with ignore rules.", InputSchema: json.RawMessage(`{"type":"object","properties":{"path":{"type":["string","null"],"description":"Directory to display (default: current directory)"},"depth":{"type":["integer","null"],"minimum":0,"description":"Maximum depth (default: 3)"},"max_files":{"type":["integer","null"],"minimum":0,"description":"Maximum files per directory (default: 20)"}}}`)},
	{Name: "list", Description: "List directory entries, directories first.", InputSchema: json.RawMessage(`{"type":"object","properties":{"path":{"type":["string","null"],"description":"Directory to list (default: current directory)"},"sizes":{"type":["boolean","null"],"description":"Show file sizes"},"show_hidden":{"type":["boolean","null"],"description":"Show hidden files"}}}`)},
	{Name: "file_ops", Description: "Copy, move, create, or remove checkout files and directories.", InputSchema: json.RawMessage(`{"type":"object","properties":{"operation":{"type":"string","description":"Operation: copy, move, mkdir, or remove"},"src":{"type":"string","description":"Source path"},"dst":{"type":["string","null"],"description":"Destination path for copy or move"}},"required":["operation","src"]}`)},
	{Name: "project_summary", Description: "Summarize current checkout file metadata.", InputSchema: json.RawMessage(`{"type":"object","properties":{"path":{"type":["string","null"],"description":"Directory to summarize (default: current directory)"}}}`)},
	{Name: "okf_validate", Description: "Validate an explicitly selected authored OKF bundle without indexing or importing it.", InputSchema: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string","description":"Bundle directory path relative to the selected checkout, or an absolute path"}},"required":["path"]}`)},
}

func isFilesystemTool(name string) bool {
	for _, tool := range filesystemTools {
		if tool.Name == name {
			return true
		}
	}
	return false
}

func filesystemArguments(raw json.RawMessage, target any) error {
	if !strings.HasPrefix(strings.TrimSpace(string(raw)), "{") {
		return fmt.Errorf("arguments must be an object")
	}
	if err := json.Unmarshal(raw, target); err != nil {
		return fmt.Errorf("invalid filesystem tool arguments: %w", err)
	}
	return nil
}

// The standalone reference reports operation failures as ordinary text. Amux
// uses the existing MCP isError convention for real failures instead.
func callFilesystemTool(ctx context.Context, directory, name string, raw json.RawMessage) storage.ToolResult {
	var output string
	var err error
	switch name {
	case "tree":
		var args struct {
			Path     *string `json:"path"`
			Depth    *uint64 `json:"depth"`
			MaxFiles *uint64 `json:"max_files"`
		}
		if err = filesystemArguments(raw, &args); err != nil {
			break
		}
		path, depth, maxFiles := ".", uint64(3), uint64(20)
		if args.Path != nil {
			path = *args.Path
		}
		if args.Depth != nil {
			depth = *args.Depth
		}
		if args.MaxFiles != nil {
			maxFiles = *args.MaxFiles
		}
		if depth > uint64(^uint(0)>>1) || maxFiles > uint64(^uint(0)>>1) {
			err = fmt.Errorf("depth or max_files exceeds supported integer range")
			break
		}
		output, err = tools.Tree(ctx, directory, path, int(depth), int(maxFiles))
	case "list":
		var args struct {
			Path       *string `json:"path"`
			Sizes      *bool   `json:"sizes"`
			ShowHidden *bool   `json:"show_hidden"`
		}
		if err = filesystemArguments(raw, &args); err != nil {
			break
		}
		path := "."
		if args.Path != nil {
			path = *args.Path
		}
		output, err = tools.List(ctx, directory, path, args.Sizes != nil && *args.Sizes, args.ShowHidden != nil && *args.ShowHidden)
	case "project_summary":
		var args struct {
			Path *string `json:"path"`
		}
		if err = filesystemArguments(raw, &args); err != nil {
			break
		}
		path := "."
		if args.Path != nil {
			path = *args.Path
		}
		output, err = tools.Summary(ctx, directory, path)
	case "okf_validate":
		var args struct {
			Path *string `json:"path"`
		}
		if err = filesystemArguments(raw, &args); err != nil {
			break
		}
		if args.Path == nil {
			err = fmt.Errorf("bundle path is required")
			break
		}
		output, err = tools.ValidateKnowledgeBundle(ctx, directory, *args.Path)
	case "file_ops":
		var args struct {
			Operation   *string `json:"operation"`
			Source      *string `json:"src"`
			Destination *string `json:"dst"`
		}
		if err = filesystemArguments(raw, &args); err != nil {
			break
		}
		if args.Operation == nil || args.Source == nil {
			err = fmt.Errorf("operation and src are required")
			break
		}
		switch *args.Operation {
		case "copy", "move":
			if args.Destination == nil {
				err = fmt.Errorf("missing dst parameter for %s", *args.Operation)
				break
			}
			if *args.Operation == "copy" {
				err = tools.Copy(ctx, directory, *args.Source, *args.Destination)
				output = fmt.Sprintf("Copied %s -> %s", *args.Source, *args.Destination)
			} else {
				err = tools.Move(ctx, directory, *args.Source, *args.Destination)
				output = fmt.Sprintf("Moved %s -> %s", *args.Source, *args.Destination)
			}
		case "mkdir":
			err = tools.Mkdir(ctx, directory, *args.Source)
			output = fmt.Sprintf("Created %s", *args.Source)
		case "remove":
			err = tools.Remove(ctx, directory, *args.Source)
			output = fmt.Sprintf("Removed %s", *args.Source)
		default:
			err = fmt.Errorf("unknown operation: %s", *args.Operation)
		}
	default:
		err = fmt.Errorf("unknown filesystem tool: %s", name)
	}
	if err != nil {
		return bundledToolError(err.Error())
	}
	return storage.ToolResult{Content: []storage.ToolText{{Type: "text", Text: output}}}
}
