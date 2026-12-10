package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"

	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/storage"
)

var memoryForgetQueryTool = storage.TaskTool{
	Name:        "memory_forget_query",
	Description: "Preview matching current memories, then apply only the reviewed IDs and revisions. A query previews; applying requires its returned plan and apply=true.",
	InputSchema: json.RawMessage(`{"type":"object","properties":{"query":{"type":"string","minLength":1},"scope":{"type":"string","enum":["project","global"]},"plan":{"type":"object","properties":{"project_ident":{"type":"string","minLength":1},"query":{"type":"string","minLength":1},"items":{"type":"array","maxItems":5,"items":{"type":"object","properties":{"id":{"type":"string","format":"uuid"},"revision":{"type":"integer","minimum":1},"content":{"type":"string"},"score":{"type":"number"}},"required":["id","revision","content","score"],"additionalProperties":false}}},"required":["project_ident","query","items"],"additionalProperties":false},"apply":{"type":"boolean"}},"additionalProperties":false}`),
}

func callMemoryForgetQuery(ctx context.Context, c *gatewayclient.Client, bound string, raw json.RawMessage) storage.ToolResult {
	var supplied map[string]json.RawMessage
	if err := json.Unmarshal(raw, &supplied); err != nil || supplied == nil {
		return bundledToolError("arguments must be an object")
	}
	for key := range supplied {
		switch key {
		case "query", "scope", "plan", "apply":
		default:
			return bundledToolError("unsupported argument: " + key)
		}
	}

	_, hasQuery := supplied["query"]
	planRaw, hasPlan := supplied["plan"]
	_, hasApply := supplied["apply"]
	if hasQuery == hasPlan {
		return bundledToolError("provide exactly one of query or plan")
	}
	if hasQuery && hasApply {
		return bundledToolError("query preview does not accept apply; pass the returned plan with apply=true")
	}

	scope := ""
	if value, ok := supplied["scope"]; ok {
		if bytes.Equal(bytes.TrimSpace(value), []byte("null")) || json.Unmarshal(value, &scope) != nil || (scope != "project" && scope != "global") {
			return bundledToolError("scope must be project or global")
		}
	}
	project, err := extraScope(bound, scope)
	if err != nil {
		return bundledToolError(err.Error())
	}

	if hasQuery {
		var query string
		if err := json.Unmarshal(supplied["query"], &query); err != nil || query == "" {
			return bundledToolError("query must be a nonempty string")
		}
		plan, err := memory.PreviewForgetQuery(ctx, c, project, query)
		return extraResult(plan, err)
	}

	var apply bool
	if !hasApply || json.Unmarshal(supplied["apply"], &apply) != nil || !apply {
		return bundledToolError("plan requires apply=true")
	}
	plan, err := memory.ReadForgetQueryPlan(bytes.NewReader(planRaw))
	if err != nil {
		return bundledToolError(err.Error())
	}
	if plan.ProjectIdent != project {
		return bundledToolError(fmt.Sprintf("forget plan scope %q does not match selected scope %q", plan.ProjectIdent, project))
	}
	result, applyErr := memory.ApplyForgetQueryPlan(ctx, c, project, plan)
	if result == nil {
		if applyErr != nil {
			return bundledToolError(applyErr.Error())
		}
		return bundledToolError("forget plan returned no result")
	}
	encoded, marshalErr := json.Marshal(result)
	if marshalErr != nil {
		return bundledToolError(marshalErr.Error())
	}
	return storage.ToolResult{
		IsError: applyErr != nil,
		Content: []storage.ToolText{{Type: "text", Text: string(encoded)}},
	}
}
