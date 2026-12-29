package mcp

import (
	"context"
	"encoding/json"
	"fmt"

	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
)

var taskScheduleTool = storage.TaskTool{Name: "task_schedule", Description: "Manage this project's scheduled tasks. A schedule saves a task and the gateway starts a new copy of it at each cron occurrence; a copy is skipped while the previous one is still open. action \"add\" saves one: name (unique in the project), cron (five fields, or a descriptor such as @hourly), title and specification of each started task, optional timezone (IANA name, default UTC) and labels (such as os:linux). \"list\" returns every schedule with its next run. \"pause\" and \"resume\" stop and continue a schedule by name. \"remove\" deletes it; tasks it started are kept. \"runs\" returns its recent occurrences, newest first, with each started task's status (limit, default 20, at most 500).",
	InputSchema: json.RawMessage(`{"type":"object","properties":{"action":{"type":"string","enum":["add","list","pause","resume","remove","runs"]},"name":{"type":"string"},"cron":{"type":"string"},"timezone":{"type":"string"},"title":{"type":"string"},"specification":{"type":"string"},"labels":{"type":"array","items":{"type":"string"}},"limit":{"type":"integer","minimum":1,"maximum":500}},"required":["action"],"additionalProperties":false}`)}

func callTaskScheduleTool(ctx context.Context, client *gatewayclient.Client, project string, args json.RawMessage) storage.ToolResult {
	var request struct {
		Action string `json:"action"`
		storage.TaskScheduleInput
		Limit int `json:"limit"`
	}
	if err := json.Unmarshal(args, &request); err != nil {
		return localGatewayToolResult(nil, err)
	}
	if request.Action != "list" && request.Name == "" {
		return localGatewayToolResult(nil, fmt.Errorf("name is required for %q", request.Action))
	}
	var result any
	var err error
	switch request.Action {
	case "add":
		if request.Timezone == "" {
			request.Timezone = "UTC"
		}
		result, err = client.CreateTaskSchedule(ctx, project, request.TaskScheduleInput)
	case "list":
		result, err = client.TaskSchedules(ctx, project)
	case "pause", "resume":
		result, err = client.SetTaskScheduleEnabled(ctx, project, request.Name, request.Action == "resume")
	case "remove":
		result, err = map[string]bool{"deleted": true}, client.DeleteTaskSchedule(ctx, project, request.Name)
	case "runs":
		if request.Limit == 0 {
			request.Limit = 20
		}
		result, err = client.TaskScheduleRuns(ctx, project, request.Name, request.Limit)
	default:
		err = fmt.Errorf("action must be add, list, pause, resume, remove or runs")
	}
	if err != nil {
		return localGatewayToolResult(nil, err)
	}
	return localGatewayToolResult(json.Marshal(result))
}
