package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/storage"
)

var memoryExtraSpecs = []bundledToolSpec{
	{Name: "memory_context", Description: "Render bounded relevant gateway memory for a task description.", Binary: "memory", Command: []string{"context"}, Args: append(memoryRetrievalArgs("description", "Task description", 5), bundledArg{Name: "scope"})},
	{Name: "memory_recall", Description: "List current memories in the selected project or global scope without incrementing access counts.", Args: []bundledArg{{Name: "scope"}, {Name: "agent"}, {Name: "memory_type"}, {Name: "tags"}, {Name: "limit", JSONTypes: []string{"string", "integer", "null"}}}},
	{Name: "memory_forget", Description: "Permanently delete one selected-scope memory by ID or prefix, guarded by its current revision.", Args: []bundledArg{{Name: "id", Required: true}, {Name: "scope"}}},
	{Name: "memory_copy", Description: "Copy one ID or the selected scope to the bound project or global scope. A base revision is required; dry_run defaults to true. Repeating a copy creates new IDs.", Args: []bundledArg{{Name: "id"}, {Name: "scope"}, {Name: "to", Required: true}, {Name: "base_revision", Required: true, JSONTypes: []string{"string", "integer"}}, {Name: "dry_run", JSONTypes: []string{"string", "boolean", "null"}}}},
	{Name: "memory_move", Description: "Move one memory ID or prefix using its record revision. Set all=true without an ID to preview the entire selected scope using its scope revision; apply=true moves that scope atomically. Destinations are the bound project or global scope.", Args: []bundledArg{{Name: "id"}, {Name: "scope"}, {Name: "to", Required: true}, {Name: "base_revision", Required: true, JSONTypes: []string{"string", "integer"}}, {Name: "all", JSONTypes: []string{"string", "boolean", "null"}}, {Name: "apply", JSONTypes: []string{"string", "boolean", "null"}}}},
	{Name: "memory_prune", Description: "Preview old, low-access records with known access baselines; dry_run defaults to true. Explicit dry_run=false permanently deletes eligible records.", Args: []bundledArg{{Name: "scope"}, {Name: "max_age_days", JSONTypes: []string{"string", "integer", "null"}}, {Name: "min_access_count", JSONTypes: []string{"string", "integer", "null"}}, {Name: "dry_run", JSONTypes: []string{"string", "boolean", "null"}}}},
	{Name: "memory_okf_get", Description: "Read one stored current OKF document in the selected scope.", Args: []bundledArg{{Name: "target", Required: true}, {Name: "scope"}}},
	{Name: "memory_okf_list", Description: "List a current OKF bundle belonging to the bound project or global scope.", Args: []bundledArg{{Name: "bundle", Required: true}, {Name: "path"}, {Name: "limit", JSONTypes: []string{"string", "integer", "null"}}}},
	{Name: "memory_okf_graph", Description: "Traverse current scoped memory relationships.", Args: []bundledArg{{Name: "target", Required: true}, {Name: "scope"}, {Name: "direction"}, {Name: "relation"}, {Name: "depth", JSONTypes: []string{"string", "integer", "null"}}, {Name: "limit", JSONTypes: []string{"string", "integer", "null"}}}},
	{Name: "memory_okf_put", Description: "Preview or replace a current OKF document in the bound project or global bundle; dry_run defaults to true. Omit target for a new record.", Args: []bundledArg{{Name: "bundle", Required: true}, {Name: "content", Required: true}, {Name: "target"}, {Name: "expected_revision", JSONTypes: []string{"string", "integer", "null"}}, {Name: "dry_run", JSONTypes: []string{"string", "boolean", "null"}}}},
}

func isMemoryExtra(name string) bool {
	if name == memoryForgetQueryTool.Name {
		return true
	}
	for _, s := range memoryExtraSpecs {
		if s.Name == name {
			return true
		}
	}
	return false
}
func extraScope(bound, value string) (string, error) {
	switch value {
	case "", "project":
		return bound, nil
	case "global":
		return memory.GlobalScopeIdent, nil
	default:
		return "", fmt.Errorf("scope must be project or global")
	}
}
func extraBundle(bound, uri string) (string, error) {
	p, err := memory.ParseOKFBundle(uri)
	if err != nil {
		return "", err
	}
	if p != bound && p != memory.GlobalScopeIdent {
		return "", fmt.Errorf("bundle is outside the bound project and global scope")
	}
	return p, nil
}

func extraMemoryID(ctx context.Context, gateway *gatewayclient.Client, project, target string) (string, error) {
	bundle, err := memory.LoadOKFCurrentBundle(ctx, gateway, project)
	if err != nil {
		return "", err
	}
	return bundle.ResolveID(target)
}
func extraInt(args map[string]string, key string, def int) (int, error) {
	if args[key] == "" {
		return def, nil
	}
	v, err := strconv.Atoi(args[key])
	if err != nil || v < 0 {
		return 0, fmt.Errorf("%s must be a nonnegative integer", key)
	}
	return v, nil
}
func extraBool(args map[string]string, key string, def bool) (bool, error) {
	if args[key] == "" {
		return def, nil
	}
	v, err := strconv.ParseBool(args[key])
	if err != nil {
		return false, fmt.Errorf("%s must be boolean", key)
	}
	return v, nil
}
func extraResult(value any, err error) storage.ToolResult {
	if err != nil {
		return memoryToolError(value, err)
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return bundledToolError(err.Error())
	}
	return storage.ToolResult{Content: []storage.ToolText{{Type: "text", Text: string(encoded)}}}
}

func memoryToolError(value any, err error) storage.ToolResult {
	if receipt, ok := value.(memory.PushResult); ok && (receipt.Action != "" || receipt.Conflict != nil || receipt.Error != nil) {
		body, marshalErr := json.Marshal(struct {
			Error  string            `json:"error"`
			Result memory.PushResult `json:"result"`
		}{err.Error(), receipt})
		if marshalErr == nil {
			return storage.ToolResult{IsError: true, Content: []storage.ToolText{{Type: "text", Text: string(body)}}}
		}
	}
	return bundledToolError(err.Error())
}
func extraText(value string, err error) storage.ToolResult {
	if err != nil {
		return bundledToolError(err.Error())
	}
	return storage.ToolResult{Content: []storage.ToolText{{Type: "text", Text: value}}}
}

func callMemoryExtra(ctx context.Context, c *gatewayclient.Client, bound, name string, raw json.RawMessage) storage.ToolResult {
	if name == memoryForgetQueryTool.Name {
		return callMemoryForgetQuery(ctx, c, bound, raw)
	}
	var spec bundledToolSpec
	for _, s := range memoryExtraSpecs {
		if s.Name == name {
			spec = s
			break
		}
	}
	var supplied map[string]json.RawMessage
	if json.Unmarshal(raw, &supplied) != nil || supplied == nil {
		return bundledToolError("arguments must be an object")
	}
	allowed := map[string]bool{}
	for _, a := range spec.Args {
		allowed[a.Name] = true
	}
	for k := range supplied {
		if !allowed[k] {
			return bundledToolError("unsupported argument: " + k)
		}
	}
	args, err := toolArguments(spec, raw)
	if err != nil {
		return bundledToolError(err.Error())
	}
	project, err := extraScope(bound, args["scope"])
	if err != nil {
		return bundledToolError(err.Error())
	}
	switch name {
	case "memory_context":
		request, err := memoryRetrievalRequest(args, "description", 5)
		if err != nil {
			return bundledToolError(err.Error())
		}
		result, err := c.RetrieveMemories(ctx, project, request)
		if err != nil {
			return bundledToolError(err.Error())
		}
		if result == nil {
			return bundledToolError("gateway returned no memory response")
		}
		return extraText(memory.FormatRecall(project, result.Results), nil)
	case "memory_recall":
		limit, err := extraInt(args, "limit", 10)
		if err != nil {
			return bundledToolError(err.Error())
		}
		f := memory.CurrentFilter{MemoryType: args["memory_type"], Tags: memoryTags(args["tags"]), Limit: limit}
		if rawAgent, ok := supplied["agent"]; ok && !bytes.Equal(bytes.TrimSpace(rawAgent), []byte("null")) {
			var agent string
			if err := json.Unmarshal(rawAgent, &agent); err != nil {
				return bundledToolError("agent must be a string")
			}
			f.Agent = &agent
		}
		records, err := memory.FilterCurrentRecords(ctx, c, project, f)
		if err == nil {
			for i := range records {
				records[i] = memory.RecallRecord(records[i])
			}
		}
		return extraResult(records, err)
	case "memory_forget":
		id, err := extraMemoryID(ctx, c, project, args["id"])
		if err != nil {
			return bundledToolError(err.Error())
		}
		v, err := memory.ForgetCurrent(ctx, c, project, id)
		return extraResult(v, err)
	case "memory_copy", "memory_move":
		target := args["to"]
		if target != bound && target != memory.GlobalScopeIdent {
			return bundledToolError("destination must be the bound project or global scope")
		}
		revision, err := strconv.ParseInt(args["base_revision"], 10, 64)
		if err != nil || revision < 0 {
			return bundledToolError("base_revision must be a nonnegative integer")
		}
		id := args["id"]
		if name == "memory_move" {
			all, err := extraBool(args, "all", false)
			if err != nil {
				return bundledToolError(err.Error())
			}
			if all {
				if id != "" {
					return bundledToolError("all=true cannot be combined with an ID")
				}
				apply, err := extraBool(args, "apply", false)
				if err != nil {
					return bundledToolError(err.Error())
				}
				v, err := c.MoveMemoryScope(ctx, project, memory.MoveScopeRequest{TargetProject: target, BaseRevision: revision, Apply: apply})
				return extraResult(v, err)
			}
			if _, suppliedApply := supplied["apply"]; suppliedApply {
				return bundledToolError("apply requires all=true")
			}
			if id == "" {
				return bundledToolError("provide a memory ID or all=true")
			}
		}
		if id != "" {
			id, err = extraMemoryID(ctx, c, project, id)
			if err != nil {
				return bundledToolError(err.Error())
			}
		}
		if name == "memory_move" {
			v, err := memory.MoveCurrentRecord(ctx, c, project, id, target, revision)
			return extraResult(v, err)
		}
		dry, err := extraBool(args, "dry_run", true)
		if err != nil {
			return bundledToolError(err.Error())
		}
		v, err := c.CopyMemory(ctx, project, memory.CopyRequest{GatewayMemoryID: id, TargetProject: target, BaseRevision: revision, DryRun: dry})
		return extraResult(v, err)
	case "memory_prune":
		days, err := extraInt(args, "max_age_days", 90)
		if err != nil {
			return bundledToolError(err.Error())
		}
		count, err := extraInt(args, "min_access_count", 0)
		if err != nil {
			return bundledToolError(err.Error())
		}
		dry, err := extraBool(args, "dry_run", true)
		if err != nil {
			return bundledToolError(err.Error())
		}
		v, err := c.PruneMemories(ctx, project, memory.PruneRequest{OlderThanDays: int64(days), MaxAccessCount: int64(count), Apply: !dry})
		return extraResult(v, err)
	case "memory_okf_get", "memory_okf_graph":
		b, err := memory.LoadOKFCurrentBundle(ctx, c, project)
		if err != nil {
			return bundledToolError(err.Error())
		}
		if name == "memory_okf_get" {
			v, err := b.Document(args["target"])
			return extraText(v, err)
		}
		direction := args["direction"]
		if direction == "" {
			direction = "out"
		}
		direction = map[string]string{"out": "outgoing", "in": "incoming", "both": "both"}[direction]
		if direction == "" {
			return bundledToolError("invalid graph direction")
		}
		depth, err := extraInt(args, "depth", 2)
		if err != nil {
			return bundledToolError(err.Error())
		}
		limit, err := extraInt(args, "limit", 100)
		if err != nil {
			return bundledToolError(err.Error())
		}
		var rel *string
		if v, ok := args["relation"]; ok {
			rel = &v
		}
		v, err := b.Graph(ctx, args["target"], memory.OKFGraphOptions{Direction: direction, Relation: rel, Depth: depth, Limit: limit})
		return extraText(v, err)
	case "memory_okf_list", "memory_okf_put":
		selected, err := extraBundle(bound, args["bundle"])
		if err != nil {
			return bundledToolError(err.Error())
		}
		if name == "memory_okf_list" {
			b, err := memory.LoadOKFCurrentBundle(ctx, c, selected)
			if err != nil {
				return bundledToolError(err.Error())
			}
			entries, err := b.List(ctx, args["path"])
			if err != nil {
				return bundledToolError(err.Error())
			}
			limit, err := extraInt(args, "limit", 200)
			if err != nil {
				return bundledToolError(err.Error())
			}
			if limit > 200 {
				limit = 200
			}
			if len(entries) > limit {
				entries = entries[:limit]
			}
			return extraResult(entries, nil)
		}
		target := args["target"]
		if target == "" {
			target = "new"
		}
		if target != "new" {
			target, err = extraMemoryID(ctx, c, selected, target)
			if err != nil {
				return bundledToolError(err.Error())
			}
		}
		var revision *int64
		if text := args["expected_revision"]; text != "" {
			v, err := strconv.ParseInt(text, 10, 64)
			if err != nil || v < 1 {
				return bundledToolError("expected_revision must be positive")
			}
			revision = &v
		}
		dry, err := extraBool(args, "dry_run", true)
		if err != nil {
			return bundledToolError(err.Error())
		}
		v, err := memory.PutOKF(ctx, c, selected, target, revision, strings.NewReader(args["content"]), dry)
		return extraResult(v, err)
	}
	return bundledToolError("unknown memory tool")
}
