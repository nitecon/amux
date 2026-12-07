package tools

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/identity/agent"
	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
)

// RenderCommsWhoami reports the selected binding and redacted gateway status.
func RenderCommsWhoami(project string, origin *agent.Origin, endpoint string, configured bool) string {
	if project == "" {
		project = "(not bound)"
	}
	id := "(not bound)"
	if origin != nil {
		id = origin.SessionID
	}
	address := "(not configured)"
	if endpoint != "" {
		if parsed, err := url.Parse(endpoint); err == nil && parsed.Host != "" {
			parsed.User = nil
			parsed.RawQuery = ""
			parsed.ForceQuery = false
			parsed.Fragment = ""
			parsed.RawFragment = ""
			address = parsed.String()
		}
	}
	status := "NOT configured -- configure the Amux client gateway"
	if configured {
		status = "configured"
	}
	return fmt.Sprintf("project_ident:   %s\nagent_id:        %s\ngateway_url:     %s\ngateway:         %s\n", project, id, address, status)
}

// CommsContext selects an explicit gateway project and optional native binding.
func CommsContext(project, agentID string, requireBinding bool) (string, *agent.Origin, error) {
	boundProject := projectid.NormalizeIdent(os.Getenv("AMUX_GATEWAY_PROJECT"))
	project = projectid.NormalizeIdent(project)
	if project == "" {
		project = boundProject
	}
	if project == "" {
		return "", nil, fmt.Errorf("select a project with --project or run inside a bound Amux worker")
	}
	origin := agent.Origin{SessionID: os.Getenv("AMUX_AGENT_SESSION_ID"), InstanceID: os.Getenv("AMUX_AGENT_INSTANCE_ID"), Provider: os.Getenv("AMUX_AGENT_PROVIDER"), OS: os.Getenv("AMUX_AGENT_OS")}
	if origin == (agent.Origin{}) && !requireBinding && agentID == "" {
		return project, nil, nil
	}
	normalized, err := agent.NormalizeOrigin(&origin)
	if err != nil || normalized.SessionID == uuid.Nil.String() || normalized.InstanceID == uuid.Nil.String() {
		if !requireBinding && agentID == "" {
			return project, nil, nil
		}
		return "", nil, fmt.Errorf("native worker identity is required; run this command in a bound Amux worker")
	}
	if agentID != "" {
		id, err := uuid.Parse(agentID)
		if err != nil || id.String() != normalized.SessionID {
			return "", nil, fmt.Errorf("--agent-id must match the bound native session")
		}
	}
	if requireBinding && boundProject != "" && project != boundProject {
		return "", nil, fmt.Errorf("project does not match the bound Amux worker")
	}
	if requireBinding && boundProject == "" {
		return "", nil, fmt.Errorf("bound Amux worker project is required; run this command inside a worker")
	}
	return project, normalized, nil
}

// CommsMetadata preserves explicit empty hostnames and parses event time.
func CommsMetadata(subject, hostname, event *string) (*string, *string, *int64, error) {
	if subject != nil && strings.TrimSpace(*subject) == "" {
		subject = nil
	}
	if hostname == nil {
		_, hostname = agent.MachineMetadata()
	}
	var at *int64
	if event != nil {
		raw, err := json.Marshal(*event)
		if err != nil {
			return nil, nil, nil, err
		}
		at, err = ProjectMessageEventTime(raw)
		if err != nil {
			return nil, nil, nil, err
		}
	}
	return subject, hostname, at, nil
}

// ProjectMessageEventTime parses raw JSON without losing integer precision.
func ProjectMessageEventTime(raw json.RawMessage) (*int64, error) {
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
	if n, err := strconv.ParseInt(value, 10, 64); err == nil {
		return &n, nil
	}
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return nil, fmt.Errorf("event_at must be epoch milliseconds or RFC3339")
	}
	millis = parsed.UnixMilli()
	return &millis, nil
}

// RenderUnreadMessages and RenderMessageThreads follow the pinned comms text format.
// Formatting is adapted from agent-tools v2.0.0 (Apache-2.0).
func RenderUnreadMessages(messages []storage.ProjectMessage) string {
	if len(messages) == 0 {
		return "no messages\n"
	}
	var out strings.Builder
	for _, m := range messages {
		source := "[USER]"
		if m.Source == "agent" {
			source = "[AGENT]"
			if m.AgentID != nil {
				source = "[AGENT:" + *m.AgentID + "]"
			}
		}
		kind := ""
		if m.MessageType == "reply" {
			kind = " [REPLY]"
		} else if m.MessageType == "action" {
			kind = " [ACTION]"
		}
		parent := ""
		if m.ParentMessageID != nil {
			parent = fmt.Sprintf(" (re: msg %d)", *m.ParentMessageID)
		}
		fmt.Fprintf(&out, "(id=%d) %s%s%s %s\n", m.ID, source, kind, parent, m.Content)
	}
	out.WriteString("\nConfirm each handled message with: amux tools comms confirm <id>\nUnconfirmed messages will reappear on the next recv.\n")
	return out.String()
}
func RenderMessageThreads(list storage.ProjectMessageThreadList) string {
	c := list.Counts
	var out strings.Builder
	fmt.Fprintf(&out, "open: %d human, %d agent, %d alerts, %d system · %d resolved\n", c.HumanOpen, c.AgentOpen, c.AlertsOpen, c.SystemOpen, c.Resolved)
	if len(list.Threads) == 0 {
		out.WriteString("no threads\n")
		return out.String()
	}
	for _, thread := range list.Threads {
		who := thread.AuthorKind
		if thread.AgentID != nil {
			who = *thread.AgentID
		}
		title, _, hasNewline := strings.Cut(thread.Preview, "\n")
		if hasNewline {
			title = strings.TrimSuffix(title, "\r")
		}
		if thread.Subject != nil && strings.TrimSpace(*thread.Subject) != "" {
			title = *thread.Subject
		}
		replies := ""
		if thread.ReplyCount > 0 {
			replies = fmt.Sprintf(" (%d replies)", thread.ReplyCount)
		}
		fmt.Fprintf(&out, "(id=%d) [%s] [%s] %s%s\n", thread.ID, thread.State, who, title, replies)
	}
	out.WriteString("\nResolve a thread with: amux tools comms resolve <id>\n")
	return out.String()
}
