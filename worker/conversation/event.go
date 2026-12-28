// Package conversation defines provider-independent events consumed by both
// desktop and headless clients. Task/conversation binding belongs to the host.
package conversation

import (
	"context"
	"encoding/json"
)

type Event struct {
	Kind       string             `json:"kind"`
	SessionID  string             `json:"session_id"`
	MessageID  string             `json:"message_id,omitempty"`
	ToolCallID string             `json:"tool_call_id,omitempty"`
	RequestID  string             `json:"request_id,omitempty"`
	Text       string             `json:"text,omitempty"`
	Title      string             `json:"title,omitempty"`
	Status     string             `json:"status,omitempty"`
	Data       json.RawMessage    `json:"data,omitempty"`
	Options    []PermissionOption `json:"options,omitempty"`
}

// MissingThreadRecoveryEvent records that a task's unavailable provider thread
// is being restored while retaining its server transcript.
func MissingThreadRecoveryEvent(nativeID, ownerSession string, generation int64) Event {
	data, _ := json.Marshal(struct {
		Phase         string `json:"phase"`
		MissingNative bool   `json:"missing_native"`
		OwnerSession  string `json:"owner_session"`
		Generation    int64  `json:"generation"`
	}{"provider_start", true, ownerSession, generation})
	return Event{Kind: "local_error", SessionID: nativeID, Status: "worker_failed", Text: "Codex could not resume the saved thread; restoring the conversation in a new thread.", Data: data}
}

// IsWorkerLifecycle identifies host lifecycle events, which may precede a
// provider session and do not imply task progress.
func IsWorkerLifecycle(event Event) bool {
	switch event.Kind {
	case "state":
		return event.Status == "worker_starting" || event.Status == "worker_connected" || event.Status == "worker_disconnected" || event.Status == "worker_stopped"
	case "local_error":
		return event.Status == "worker_failed"
	default:
		return false
	}
}

type PermissionOption struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Kind string `json:"kind"`
}

// Command is client intent. A permission references the persisted event UUID,
// never an unscoped provider request ID which may be reused in another turn.
type Command struct {
	Kind              string `json:"kind"`
	Text              string `json:"text,omitempty"`
	PermissionEventID string `json:"permission_event_id,omitempty"`
	OptionID          string `json:"option_id,omitempty"`
	PromptCommandID   string `json:"prompt_command_id,omitempty"`
}
type Sink func(context.Context, Event) error
