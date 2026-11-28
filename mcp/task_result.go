package mcp

import (
	"encoding/json"

	"github.com/nitecon/amux/storage"
)

func localGatewayToolResult(raw json.RawMessage, err error) storage.ToolResult {
	text := string(raw)
	if err != nil {
		text = err.Error()
	}
	return storage.ToolResult{Content: []storage.ToolText{{Type: "text", Text: text}}, IsError: err != nil}
}
