package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"

	"github.com/nitecon/amux/config"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
)

var logsTool = storage.TaskTool{Name: "logs", Description: "Read recent Amux logs to diagnose a problem with Amux itself, such as an agent that does not start, a task that is not assigned, or a gateway request that is refused. source \"client\" returns the log of the Amux client on this machine: agent startup, worker pools, worktrees and the gateway requests it made. source \"server\" returns the gateway's log: every refused or failed request with its method, path, status and reason. lines is how many of the newest lines to return (default 100, at most 1000). contains keeps only lines holding that text, for example a task ID, a session ID or \"409\".",
	InputSchema: json.RawMessage(`{"type":"object","properties":{"source":{"type":"string","enum":["client","server"]},"lines":{"type":"integer","minimum":1,"maximum":1000},"contains":{"type":"string"}},"required":["source"],"additionalProperties":false}`)}

// logStyle matches the colour sequences the console log writer emits.
var logStyle = regexp.MustCompile("\x1b\\[[0-9;]*m")

// clientLogWindow is how much of the end of the client log is searched.
const clientLogWindow = 8 << 20

func callLogsTool(ctx context.Context, client *gatewayclient.Client, args json.RawMessage) storage.ToolResult {
	var request struct {
		Source   string `json:"source"`
		Lines    int    `json:"lines"`
		Contains string `json:"contains"`
	}
	if err := json.Unmarshal(args, &request); err != nil {
		return localGatewayToolResult(nil, err)
	}
	if request.Lines == 0 {
		request.Lines = 100
	}
	if request.Lines < 1 || request.Lines > 1000 {
		return localGatewayToolResult(nil, fmt.Errorf("lines must be from 1 through 1000"))
	}
	var lines []string
	var err error
	switch request.Source {
	case "server":
		lines, err = client.ServerLogs(ctx, request.Lines, request.Contains)
	case "client":
		var path string
		if path, err = config.ClientLogPath(); err == nil {
			lines, err = logFileTail(path, request.Lines, request.Contains)
		}
	default:
		err = fmt.Errorf("source must be client or server")
	}
	if err != nil {
		return localGatewayToolResult(nil, err)
	}
	return localGatewayToolResult([]byte(strings.Join(lines, "\n")), nil)
}

// logFileTail returns up to limit of the newest lines of a log file that
// contain the text, oldest first and without colour sequences.
func logFileTail(path string, limit int, contains string) ([]string, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	start := max(info.Size()-clientLogWindow, 0)
	raw, err := io.ReadAll(io.NewSectionReader(file, start, info.Size()-start))
	if err != nil {
		return nil, err
	}
	all := strings.Split(strings.TrimRight(logStyle.ReplaceAllString(string(raw), ""), "\n"), "\n")
	if start > 0 && len(all) > 0 {
		// The window starts inside a line.
		all = all[1:]
	}
	matched := make([]string, 0, limit)
	for i := len(all) - 1; i >= 0 && len(matched) < limit; i-- {
		if all[i] != "" && (contains == "" || strings.Contains(all[i], contains)) {
			matched = append(matched, all[i])
		}
	}
	for i, j := 0, len(matched)-1; i < j; i, j = i+1, j-1 {
		matched[i], matched[j] = matched[j], matched[i]
	}
	return matched, nil
}
