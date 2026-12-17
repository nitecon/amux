package tools

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/identity/agent"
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
