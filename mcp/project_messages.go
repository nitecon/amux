package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/identity/agent"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker"
)

var projectMessageMCPTools = []storage.TaskTool{
	{Name: "project_message_send", Description: "Send authorized communication to this session's project using its bound identity and the gateway's configured channel. Inspect the thread before retrying an uncertain result.", InputSchema: projectMessageWriteSchema(false)},
	{Name: "project_messages_unread", Description: "Read unconfirmed project messages for this bound agent session. Reading does not confirm them.", InputSchema: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`)},
	{Name: "project_message_confirm", Description: "Confirm a project message as read for this bound agent session.", InputSchema: projectMessageIDSchema},
	{Name: "project_message_reply", Description: "Send an authorized threaded reply in this session's project. Inspect the thread before retrying an uncertain result.", InputSchema: projectMessageWriteSchema(true)},
	{Name: "project_message_action", Description: "Report authorized work on a project message as a threaded action. The gateway prefixes an automatically derived subject with [ACTION].", InputSchema: projectMessageWriteSchema(true)},
	{Name: "project_messages_list", Description: "List this project's conversation threads and counts. Defaults to unresolved threads, limit 50; offset selects later pages.", InputSchema: json.RawMessage(`{"type":"object","properties":{"state":{"type":"string","enum":["open","acknowledged","answered","resolved","unresolved","all"],"default":"unresolved"},"kinds":{"type":"array","items":{"type":"string","enum":["human","agent","bot","webhook","system"]}},"limit":{"type":"integer","minimum":0,"default":50},"offset":{"type":"integer","minimum":0}},"additionalProperties":false}`)},
	{Name: "project_message_resolve", Description: "Mark an authorized project message resolved. Use the thread root ID to clear that inbox thread; resolving a reply affects only the reply. Returns whether the message changed.", InputSchema: projectMessageIDSchema},
}

var projectMessageIDSchema = json.RawMessage(`{"type":"object","properties":{"id":{"type":"integer","minimum":1}},"required":["id"],"additionalProperties":false}`)

func projectMessageWriteSchema(parent bool) json.RawMessage {
	id, required := "", `"body"`
	if parent {
		id, required = `"id":{"type":"integer","minimum":1},`, `"id","body"`
	}
	return json.RawMessage(`{"type":"object","properties":{` + id + `"body":{"type":"string","minLength":1},"subject":{"type":"string"},"hostname":{"type":"string","description":"Defaults to this machine's hostname; an empty string selects the gateway session-ID fallback."},"event_at":{"oneOf":[{"type":"integer"},{"type":"string"}],"description":"Event time as epoch milliseconds or RFC3339. Omission uses gateway receipt time."}},"required":[` + required + `],"additionalProperties":false}`)
}

func isProjectMessageMCP(name string) bool {
	for _, tool := range projectMessageMCPTools {
		if tool.Name == name {
			return true
		}
	}
	return false
}

func callProjectMessageMCP(ctx context.Context, client *gatewayclient.Client, binding worker.HandoffBinding, name string, raw json.RawMessage) storage.ToolResult {
	var request struct {
		ID       int64           `json:"id"`
		Body     string          `json:"body"`
		Subject  *string         `json:"subject"`
		Hostname *string         `json:"hostname"`
		EventAt  json.RawMessage `json:"event_at"`
		State    string          `json:"state"`
		Kinds    []string        `json:"kinds"`
		Limit    *uint64         `json:"limit"`
		Offset   uint64          `json:"offset"`
	}
	if !strings.HasPrefix(strings.TrimSpace(string(raw)), "{") {
		return localGatewayToolResult(nil, fmt.Errorf("message arguments must be an object"))
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		return localGatewayToolResult(nil, fmt.Errorf("invalid message arguments: %w", err))
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return localGatewayToolResult(nil, fmt.Errorf("message arguments require one object"))
	}
	var output any
	var err error
	switch name {
	case "project_messages_unread":
		output, err = client.UnreadProjectMessages(ctx, binding.Project, binding.Owner)
	case "project_message_confirm":
		var confirmed bool
		confirmed, err = client.ConfirmProjectMessage(ctx, binding.Project, request.ID, binding.Owner)
		output = map[string]bool{"confirmed": confirmed}
	case "project_message_resolve":
		var changed bool
		changed, err = client.ResolveProjectMessage(ctx, binding.Project, request.ID, binding.Owner)
		output = map[string]bool{"changed": changed}
	case "project_messages_list":
		if request.State == "" {
			request.State = "unresolved"
		}
		if request.Limit == nil {
			limit := uint64(50)
			request.Limit = &limit
		}
		output, err = client.ListProjectMessageThreads(ctx, binding.Project, gatewayclient.ProjectMessageListQuery{State: request.State, Kinds: request.Kinds, Limit: request.Limit, Offset: request.Offset})
	case "project_message_send", "project_message_reply", "project_message_action":
		at, parseErr := projectMessageEventTime(request.EventAt)
		if parseErr != nil {
			return localGatewayToolResult(nil, parseErr)
		}
		if request.Hostname == nil {
			_, request.Hostname = agent.MachineMetadata()
		}
		input := gatewayclient.ProjectMessageInput{Body: &request.Body, Subject: request.Subject, Hostname: request.Hostname, EventAt: at}
		switch name {
		case "project_message_send":
			output, err = client.SendProjectMessage(ctx, binding.Project, input, binding.Owner)
		case "project_message_reply":
			output, err = client.ReplyToProjectMessage(ctx, binding.Project, request.ID, input, binding.Owner)
		case "project_message_action":
			output, err = client.TakeProjectMessageAction(ctx, binding.Project, request.ID, input, binding.Owner)
		}
	default:
		return localGatewayToolResult(nil, fmt.Errorf("unknown project message tool"))
	}
	if err != nil {
		return localGatewayToolResult(nil, err)
	}
	return localGatewayToolResult(json.Marshal(output))
}

func projectMessageEventTime(raw json.RawMessage) (*int64, error) {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, nil
	}
	var millis int64
	if json.Unmarshal(raw, &millis) == nil {
		return &millis, nil
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, fmt.Errorf("event_at must be epoch milliseconds or RFC3339")
	}
	value = strings.TrimSpace(value)
	if parsed, err := strconv.ParseInt(value, 10, 64); err == nil {
		return &parsed, nil
	}
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return nil, fmt.Errorf("event_at must be epoch milliseconds or RFC3339")
	}
	millis = parsed.UnixMilli()
	return &millis, nil
}
