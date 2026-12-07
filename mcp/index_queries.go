package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"math"

	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/tools"
)

var findFilesTool = storage.TaskTool{Name: "find_files", Description: "Search current checkout file metadata.", InputSchema: json.RawMessage(`{"type":"object","properties":{"pattern":{"type":["string","null"]},"extension":{"type":["string","null"]},"min_size":{"type":["integer","null"],"minimum":0},"max_size":{"type":["integer","null"],"minimum":0},"limit":{"type":["integer","null"],"minimum":0}}}`)}
var indexedQueryTools = []storage.TaskTool{
	{Name: "build_index", Description: "Refresh the bound checkout's complete native index. Rebuild does not delete other data.", InputSchema: json.RawMessage(`{"type":"object","properties":{"path":{"type":["string","null"]},"rebuild":{"type":["boolean","null"]}}}`)},
	{Name: "search_symbols", Description: "Search indexed checkout symbols by name, kind, and file pattern.", InputSchema: json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"},"kind":{"type":["string","null"]},"file_pattern":{"type":["string","null"]},"limit":{"type":["integer","null"],"minimum":0}},"required":["query"]}`)},
}

func callIndexQuery(ctx context.Context, c *gatewayclient.Client, project, directory, name string, raw json.RawMessage) storage.ToolResult {
	var out string
	var err error
	switch name {
	case "find_files":
		var a struct {
			Pattern   *string `json:"pattern"`
			Extension *string `json:"extension"`
			Min       *uint64 `json:"min_size"`
			Max       *uint64 `json:"max_size"`
			Limit     *uint64 `json:"limit"`
		}
		if err = json.Unmarshal(raw, &a); err != nil {
			break
		}
		limit := uint64(20)
		if a.Limit != nil {
			limit = *a.Limit
		}
		out, err = tools.FindFiles(ctx, directory, tools.FindFilesOptions{Pattern: a.Pattern, Extension: a.Extension, MinSize: a.Min, MaxSize: a.Max, Limit: limit})
	case "build_index":
		var a struct {
			Path    *string `json:"path"`
			Rebuild *bool   `json:"rebuild"`
		}
		if err = json.Unmarshal(raw, &a); err != nil {
			break
		}
		rebuild := false
		if a.Rebuild != nil {
			rebuild = *a.Rebuild
		}
		out, err = tools.RefreshIndex(ctx, c, project, directory, a.Path, rebuild)
	case "search_symbols":
		var a struct {
			Query *string `json:"query"`
			Kind  *string `json:"kind"`
			File  *string `json:"file_pattern"`
			Limit *uint64 `json:"limit"`
		}
		if err = json.Unmarshal(raw, &a); err != nil {
			break
		}
		if a.Query == nil {
			err = fmt.Errorf("query is required")
			break
		}
		limit := uint64(20)
		if a.Limit != nil {
			limit = *a.Limit
		}
		if limit > uint64(math.MaxInt) {
			err = fmt.Errorf("search limit exceeds supported range")
			break
		}
		file := ""
		if a.File != nil {
			file = *a.File
		}
		out, err = tools.Search(ctx, c, project, directory, *a.Query, tools.SearchOptions{File: file, Kind: a.Kind, Limit: int(limit)})
		if err == nil && out == "" {
			out = fmt.Sprintf("No symbols found matching '%s'", *a.Query)
		}
	default:
		err = fmt.Errorf("unknown index query")
	}
	if err != nil {
		return bundledToolError(err.Error())
	}
	return storage.ToolResult{Content: []storage.ToolText{{Type: "text", Text: out}}}
}
