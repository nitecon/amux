package mcp

import (
	"os"

	"github.com/nitecon/amux/storage"
)

type checkoutContext struct{ Directory string }

func (r checkoutContext) workingDirectory() string {
	if r.Directory != "" {
		return r.Directory
	}
	if project := os.Getenv("AMUX_AGENT_PROJECT"); project != "" {
		if info, err := os.Stat(project); err == nil && info.IsDir() {
			return project
		}
	}
	if current, err := os.Getwd(); err == nil {
		return current
	}
	return "."
}

func bundledToolError(text string) storage.ToolResult {
	return storage.ToolResult{Content: []storage.ToolText{{Type: "text", Text: text}}, IsError: true}
}
