package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/google/uuid"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/identity/agent"
)

// The managed launcher supplies these values to CLI tools and the MCP process.
const (
	HandoffJournalEnv = "AMUX_INTERNAL_WORKER_JOURNAL"
	HandoffRunEnv     = "AMUX_INTERNAL_WORKER_RUN"
)

// HandoffBinding identifies the active worker and the checkout used by the
// provider. CLI calls derive the conversation from the saved run.
type HandoffBinding struct {
	JournalPath, RunID, Project, ConversationID, Directory string
	Owner                                                  agent.Origin
}

type HandoffAcceptance struct {
	TaskID      string `json:"task_id"`
	OperationID string `json:"operation_id"`
	Status      string `json:"status"`
}

// StageTaskHandoff accepts a verified local request. The worker publishes it
// after the current provider turn and its outbox finish.
func StageTaskHandoff(ctx context.Context, client *gatewayclient.Client, binding HandoffBinding, taskID string, request gatewayclient.TaskHandoffRequest) (*HandoffAcceptance, error) {
	return stageTaskHandoff(ctx, client, binding, taskID, request, projectid.ResolveCheckout)
}

func stageTaskHandoff(ctx context.Context, client *gatewayclient.Client, binding HandoffBinding, taskID string, request gatewayclient.TaskHandoffRequest, resolve presenceCheckoutResolver) (*HandoffAcceptance, error) {
	operation, err := uuid.Parse(request.Proof.OperationID)
	if err != nil || operation == uuid.Nil || operation.String() != request.Proof.OperationID || !request.Proof.Confirmed {
		return nil, fmt.Errorf("confirm the exact published commit from the handoff preview")
	}
	if !filepath.IsAbs(binding.JournalPath) {
		return nil, fmt.Errorf("handoff confirmation requires a managed Amux worker run")
	}
	info, err := os.Lstat(binding.JournalPath)
	if err != nil || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("handoff confirmation requires an existing worker journal")
	}
	store, err := storage.Open(ctx, binding.JournalPath)
	if err != nil {
		return nil, err
	}
	defer store.Close()
	if binding.RunID == "" {
		binding.RunID, err = store.ConversationWorkerRunID(ctx, client.Endpoint(), binding.Project, taskID)
		if err != nil {
			return nil, err
		}
		if binding.RunID == "" {
			return nil, fmt.Errorf("handoff confirmation requires the sender’s local managed worker run")
		}
	}
	run, err := store.WorkerRun(ctx, binding.RunID)
	if err != nil {
		return nil, err
	}
	if run.Owner != binding.Owner || run.Server != client.Endpoint() || run.Project != binding.Project || run.ConversationID != taskID ||
		(binding.ConversationID != "" && run.ConversationID != binding.ConversationID) {
		return nil, storage.ErrTaskOwnership
	}
	raw, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	accepted := &HandoffAcceptance{TaskID: taskID, OperationID: operation.String(), Status: "accepted_pending"}
	staged, err := store.WorkerHandoff(ctx, run.ID)
	if err != nil {
		return nil, err
	}
	if staged != nil {
		// Replaying an accepted operation must not depend on a checkout
		// that may have moved or been removed after the transfer.
		if err := store.StageWorkerHandoff(ctx, run.ID, run.Owner, run.ThreadGeneration, operation.String(), staged.Directory, raw); err != nil {
			return nil, err
		}
		if staged.State == storage.WorkerHandoffCompleted {
			accepted.Status = "transferred"
		}
		return accepted, nil
	}
	thread, err := client.Conversation(ctx, run.Project, run.ConversationID)
	if err != nil {
		return nil, err
	}
	if thread.ID != run.ConversationID || thread.ProjectIdent != run.Project || thread.Owner != binding.Owner ||
		thread.Generation != run.ThreadGeneration || thread.TaskID != taskID {
		return nil, storage.ErrTaskOwnership
	}
	checkout, err := resolve(ctx, binding.Directory)
	if err != nil {
		return nil, err
	}
	preview, err := client.PreviewTaskHandoff(ctx, run.Project, taskID, request.Target.Origin.SessionID,
		checkout.Directory, request.Proof.Instructions, binding.Owner)
	if err != nil {
		return nil, err
	}
	preview.Proof.OperationID = request.Proof.OperationID
	preview.Proof.Confirmed = true
	if *preview != request {
		return nil, fmt.Errorf("task, recipient, or published commit changed; request a fresh handoff preview")
	}
	if err := store.StageWorkerHandoff(ctx, run.ID, run.Owner, run.ThreadGeneration, operation.String(), checkout.Directory, raw); err != nil {
		return nil, err
	}
	return accepted, nil
}
