package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"

	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/tools"
	"github.com/nitecon/amux/worker"
)

var remotePatternTools = []storage.TaskTool{
	{Name: "pattern_list", Description: "List latest active patterns by default, optionally filtered by label or exact category.", InputSchema: json.RawMessage(`{"type":"object","properties":{"label":{"type":"string"},"category":{"type":"string"},"version":{"type":"string"},"state":{"type":"string"}},"additionalProperties":false}`)},
	{Name: "pattern_search", Description: "Search global patterns; version and state are unfiltered by default.", InputSchema: json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"},"label":{"type":"string"},"category":{"type":"string"},"version":{"type":"string"},"state":{"type":"string"},"superseded_by":{"type":"string"}},"required":["query"],"additionalProperties":false}`)},
	{Name: "pattern_get", Description: "Read one pattern by ID or slug.", InputSchema: patternIDSchema},
	{Name: "pattern_create", Description: "Create a pattern; inspect the library before retrying an uncertain write.", InputSchema: json.RawMessage(`{"type":"object","properties":{"title":{"type":"string","minLength":1},"slug":{"type":"string"},"summary":{"type":"string"},"body":{"type":"string","minLength":1},"labels":{"type":"array","items":{"type":"string"}},"categories":{"type":"array","items":{"type":"string"}},"version":{"type":"string"},"state":{"type":"string"},"superseded_by":{"type":"string"}},"required":["title","body"],"additionalProperties":false}`)},
	{Name: "pattern_update", Description: "Update a pattern; supplied labels/categories replace the merged set, and an empty merged set leaves it unchanged. Inspect before retrying an uncertain write.", InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","minLength":1},"title":{"type":"string"},"slug":{"type":"string"},"summary":{"type":"string"},"body":{"type":"string"},"labels":{"type":"array","items":{"type":"string"}},"categories":{"type":"array","items":{"type":"string"}},"version":{"type":"string"},"state":{"type":"string"},"superseded_by":{"type":"string"}},"required":["id"],"additionalProperties":false}`)},
	{Name: "pattern_delete", Description: "Delete a pattern; inspect the library before retrying an uncertain write.", InputSchema: patternIDSchema},
	{Name: "pattern_comments", Description: "Read comments on a pattern.", InputSchema: patternIDSchema},
	{Name: "pattern_comment", Description: "Add a comment as the bound native session; inspect comments before retrying an uncertain write.", InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","minLength":1},"content":{"type":"string","minLength":1}},"required":["id","content"],"additionalProperties":false}`)},
}
var patternIDSchema = json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","minLength":1}},"required":["id"],"additionalProperties":false}`)

func isRemotePatternTool(name string) bool {
	for _, t := range remotePatternTools {
		if t.Name == name {
			return true
		}
	}
	return false
}
func callRemotePattern(ctx context.Context, c *gatewayclient.Client, b worker.HandoffBinding, name string, raw json.RawMessage) storage.ToolResult {
	var a struct {
		ID           string   `json:"id"`
		Query        *string  `json:"query"`
		Label        *string  `json:"label"`
		Category     *string  `json:"category"`
		Version      *string  `json:"version"`
		State        *string  `json:"state"`
		SupersededBy *string  `json:"superseded_by"`
		Title        *string  `json:"title"`
		Slug         *string  `json:"slug"`
		Summary      *string  `json:"summary"`
		Body         *string  `json:"body"`
		Labels       []string `json:"labels"`
		Categories   []string `json:"categories"`
		Content      string   `json:"content"`
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return localGatewayToolResult(nil, fmt.Errorf("pattern arguments must be an object"))
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&a); err != nil {
		return localGatewayToolResult(nil, fmt.Errorf("invalid pattern arguments: %w", err))
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return localGatewayToolResult(nil, fmt.Errorf("pattern arguments require one object"))
	}
	var out any
	var err error
	switch name {
	case "pattern_list", "pattern_search":
		if name == "pattern_list" {
			if a.Version == nil {
				v := "latest"
				a.Version = &v
			}
			if a.State == nil {
				s := "active"
				a.State = &s
			}
		}
		var items []storage.PatternSummary
		items, err = c.ListPatterns(ctx, b.Owner, storage.PatternFilters{Query: a.Query, Label: a.Label, Version: a.Version, State: a.State, SupersededBy: a.SupersededBy})
		if err == nil {
			out = tools.ProjectPatternSummaries(items, a.Category)
		}
	case "pattern_get":
		var p *storage.Pattern
		p, err = c.GetPattern(ctx, b.Owner, a.ID)
		if err == nil {
			out = tools.ProjectPattern(*p)
		}
	case "pattern_create":
		title, body := "", ""
		if a.Title != nil {
			title = *a.Title
		}
		if a.Body != nil {
			body = *a.Body
		}
		version, state := "draft", "active"
		if a.Version != nil {
			version = *a.Version
		}
		if a.State != nil {
			state = *a.State
		}
		var p *storage.Pattern
		p, err = c.CreatePattern(ctx, b.Owner, gatewayclient.PatternCreate{Title: title, Slug: a.Slug, Summary: a.Summary, Body: body, Labels: tools.PatternLabels(a.Labels, a.Categories), Version: version, State: state, SupersededBy: a.SupersededBy})
		if err == nil {
			out = tools.ProjectPattern(*p)
		}
	case "pattern_update":
		var p *storage.Pattern
		p, err = c.UpdatePattern(ctx, b.Owner, a.ID, gatewayclient.PatternUpdate{Title: a.Title, Slug: a.Slug, Summary: a.Summary, Body: a.Body, Labels: tools.PatternLabels(a.Labels, a.Categories), Version: a.Version, State: a.State, SupersededBy: a.SupersededBy})
		if err == nil {
			out = tools.ProjectPattern(*p)
		}
	case "pattern_delete":
		var deleted bool
		deleted, err = c.DeletePattern(ctx, b.Owner, a.ID)
		out = map[string]bool{"deleted": deleted}
	case "pattern_comments":
		out, err = c.PatternComments(ctx, b.Owner, a.ID)
	case "pattern_comment":
		out, err = c.CommentPattern(ctx, b.Owner, a.ID, a.Content)
	default:
		return localGatewayToolResult(nil, fmt.Errorf("unknown pattern tool"))
	}
	if err != nil {
		return localGatewayToolResult(nil, err)
	}
	return localGatewayToolResult(json.Marshal(out))
}
