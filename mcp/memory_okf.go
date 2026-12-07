package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/storage"
)

var memoryOKFValidateTool = storage.TaskTool{
	Name:        "memory_okf_validate",
	Description: "Validate a memory OKF document without storing it.",
	InputSchema: json.RawMessage(`{"type":"object","properties":{"content":{"type":"string","description":"Complete memory OKF document"}},"required":["content"]}`),
}

func callMemoryOKFValidate(ctx context.Context, raw json.RawMessage) storage.ToolResult {
	var args struct {
		Content *string `json:"content"`
	}
	if err := filesystemArguments(raw, &args); err != nil {
		return bundledToolError(err.Error())
	}
	if args.Content == nil {
		return bundledToolError("content is required")
	}
	count, err := memory.ValidateOKF(ctx, strings.NewReader(*args.Content))
	if err != nil {
		return bundledToolError(err.Error())
	}
	return storage.ToolResult{Content: []storage.ToolText{{Type: "text", Text: fmt.Sprintf(`<result status="okf_valid" diagnostics="%d"/>`, count)}}}
}
