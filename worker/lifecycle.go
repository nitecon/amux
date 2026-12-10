package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/nitecon/amux/conversation"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
)

// recordLifecycle uses the same ordered journal as provider output. A native
// session may not exist yet; the conversation and execution already do.
func recordLifecycle(ctx context.Context, config Config, phase, status string, cause error) error {
	if config.followUp && config.poolStartup && status == "worker_starting" {
		return nil
	}
	run, err := config.Store.WorkerRun(ctx, config.RunID)
	if err != nil {
		return err
	}
	var count int
	var startup *providerStartFailure
	if errors.As(cause, &startup) {
		count = startup.count
	}
	data, err := json.Marshal(struct {
		Phase string `json:"phase"`
		RunID string `json:"run_id"`
		Count int    `json:"count,omitempty"`
	}{phase, run.ID, count})
	if err != nil {
		return err
	}
	event := conversation.Event{Kind: "state", SessionID: run.NativeSessionID, Status: status, Data: data}
	switch status {
	case "worker_starting":
		event.Text = "Agent starting: " + phase
	case "worker_connected":
		event.Text = "Agent process connected"
		if strings.HasPrefix(phase, "gateway_") {
			event.Text = "Gateway connection established"
		}
	case "worker_disconnected":
		event.Text = fmt.Sprintf("Gateway connection interrupted: %v", cause)
	case "worker_stopped":
		event.Text = "Agent stopped"
	case "worker_failed":
		event.Kind = "local_error"
		event.Text = fmt.Sprintf("Agent %s failed: %v", phase, cause)
	default:
		return fmt.Errorf("unknown worker lifecycle status")
	}
	event.Text = strings.ToValidUTF8(event.Text, "\uFFFD")
	if len(event.Text) > 64<<10 {
		// Keep the final stderr diagnostic rather than cutting the actual
		// failure off the end of a verbose provider's captured tail.
		prefix := "Agent " + phase + ": …"
		tail := event.Text[len(event.Text)-((64<<10)-len(prefix)):]
		for !utf8.ValidString(tail) {
			tail = tail[1:]
		}
		event.Text = prefix + tail
	}
	_, err = config.Store.QueueWorkerEvent(ctx, run.ID, event)
	return err
}

// Record one outage per retry episode in the durable journal. On recovery,
// publish the acknowledgement before allowing instance preparation to proceed.
func flushWithLifecycle(ctx context.Context, config Config) error {
	interrupted := false
	observe := func(run storage.WorkerRun, id string, event conversation.Event) {
		// Replay may include an outage saved by a previous process. Resolve it
		// through the same journal after delivery rather than losing recovery
		// when the original retry context ended while offline.
		var data struct {
			Phase string `json:"phase"`
		}
		if conversation.IsWorkerLifecycle(event) && json.Unmarshal(event.Data, &data) == nil && data.Phase == "gateway_append" {
			switch event.Status {
			case "worker_disconnected":
				interrupted = true
			case "worker_connected":
				interrupted = false
			}
		}
		if config.Observe != nil {
			config.Observe(run, id, event)
		}
	}
	return retry(ctx, func() error {
		err := flush(ctx, config.Store, config.Client, config.RunID, observe)
		if err != nil {
			if ctx.Err() == nil && gatewayclient.Retryable(err) && !interrupted {
				interrupted = true
				if saveErr := recordLifecycle(ctx, config, "gateway_append", "worker_disconnected", err); saveErr != nil {
					return saveErr
				}
			}
			return err
		}
		if interrupted {
			interrupted = false
			if err := recordLifecycle(ctx, config, "gateway_append", "worker_connected", nil); err != nil {
				return err
			}
			return flush(ctx, config.Store, config.Client, config.RunID, observe)
		}
		return nil
	})
}

// A lost takeover acknowledgement can leave a pending local instance while
// the gateway already accepted it. Only diagnostics can be queued in that
// state, and only one of these two exact journal identities may publish them.
func lifecyclePublisher(ctx context.Context, client *gatewayclient.Client, run storage.WorkerRun, entry storage.WorkerOutboxEntry) (storage.WorkerRun, error) {
	if run.PendingInstanceID == "" {
		return run, nil
	}
	var event conversation.Event
	if entry.Kind != "event" || json.Unmarshal(entry.Payload, &event) != nil || !conversation.IsWorkerLifecycle(event) {
		return run, storage.ErrConversationConflict
	}
	current, err := client.Conversation(ctx, run.Project, run.ConversationID)
	if err != nil {
		return run, err
	}
	pending := run.Owner
	pending.InstanceID = run.PendingInstanceID
	if current.Generation != run.ThreadGeneration || (current.Owner != run.Owner && current.Owner != pending) {
		return run, storage.ErrTaskOwnership
	}
	run.Owner = current.Owner
	return run, nil
}
