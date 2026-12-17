package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	gatewayclient "github.com/nitecon/amux/gateway/client"
	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/conversation"
	"github.com/nitecon/amux/worktrees"
)

type handoffCheckoutReader struct {
	resolve func(context.Context, string) (projectid.Identity, error)
	managed func(context.Context, string) bool
}

// finishStagedHandoff drains the durable source transcript only after the
// provider turn has ended, then confirms the exact staged operation. The local
// journal fence makes the empty outbox observation stable against concurrent
// provider events.
func finishStagedHandoff(ctx context.Context, config Config, run *storage.WorkerRun, staged *storage.WorkerHandoff, recoverTurn bool) (bool, error) {
	if staged == nil {
		return false, nil
	}
	// A Watch/flush worker can observe the committed transfer and cancel the
	// provider context before this finalizer persists its local receipt. Keep the
	// handoff transaction alive long enough to resolve that outcome durably.
	finalCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
	defer cancel()
	ctx = finalCtx
	if staged.State == storage.WorkerHandoffCompleted {
		return true, nil
	}
	var handoff *storage.WorkerHandoff
	var err error
	if recoverTurn {
		handoff, err = config.Store.RecoverWorkerHandoff(ctx, run.ID, staged.Owner, staged.Generation, staged.OperationID)
	} else {
		handoff, err = config.Store.BeginWorkerHandoffDrain(ctx, run.ID, staged.Owner, staged.Generation, staged.OperationID)
	}
	if err != nil {
		return false, err
	}
	var request gatewayclient.TaskHandoffRequest
	if err = json.Unmarshal(handoff.Request, &request); err != nil || !request.Proof.Confirmed || request.Proof.OperationID != handoff.OperationID {
		return false, fmt.Errorf("saved worker handoff is invalid")
	}

	// Verify and lock the exact checkout from the staged preview. On restart the
	// saved WorkerRun directory may be only the repository root; re-provisioning
	// here could move the branch before the proof is checked.
	thread, err := retryValue(ctx, func() (*storage.Conversation, error) {
		return config.Client.Conversation(ctx, run.Project, run.ConversationID)
	})
	if err != nil {
		return false, err
	}
	if thread.TaskID == "" {
		return false, fmt.Errorf("staged handoff has no task conversation")
	}
	task, err := retryValue(ctx, func() (*storage.Task, error) {
		return config.Client.Task(ctx, run.Project, thread.TaskID)
	})
	if err != nil {
		return false, err
	}
	checkoutDirectory := handoff.Directory
	var checkoutLease *os.File
	if task.OwnerOrigin != nil && *task.OwnerOrigin == run.Owner {
		binding, bindingErr := config.Client.TaskCheckoutBinding(ctx, run.Project, task.ID)
		if bindingErr != nil {
			return false, bindingErr
		}
		if binding == nil || !binding.Published || binding.Repository != request.Proof.Repository ||
			binding.Remote != request.Proof.Remote || binding.Branch != request.Proof.Branch {
			return cancelStagedHandoff(ctx, config, run, handoff, "the published task checkout changed after handoff was staged")
		}
		if !filepath.IsAbs(handoff.Directory) {
			return cancelStagedHandoff(ctx, config, run, handoff, "the staged handoff checkout path is invalid")
		}
		reader := config.handoffCheckout
		if reader == nil {
			reader = &handoffCheckoutReader{
				resolve: projectid.ResolveCheckout,
				managed: func(ctx context.Context, directory string) bool {
					return worktrees.New(directory).IsManagedWorktree(ctx)
				},
			}
		}
		checkout, resolveErr := reader.resolve(ctx, handoff.Directory)
		if resolveErr != nil || filepath.Clean(checkout.Directory) != filepath.Clean(handoff.Directory) || checkout.Upstream != binding.Repository {
			return cancelStagedHandoff(ctx, config, run, handoff, "the exact staged task checkout is no longer available")
		}
		if binding.LargeRepository {
			root, rootErr := reader.resolve(ctx, run.Directory)
			if rootErr != nil || root.Directory != checkout.Directory {
				return cancelStagedHandoff(ctx, config, run, handoff, "the staged large-repository checkout changed")
			}
		} else if !reader.managed(ctx, checkout.Directory) {
			return cancelStagedHandoff(ctx, config, run, handoff, "the staged task checkout is not an Amux-managed worktree")
		}
		current, currentErr := reader.resolve(ctx, run.Directory)
		alreadyReserved := currentErr == nil && current.Directory == checkout.Directory
		if recoverTurn || !alreadyReserved {
			checkoutLease, err = worktrees.New(checkout.Directory).LockCheckout()
			if err != nil {
				return false, err
			}
			defer checkoutLease.Close()
		}
		checkoutDirectory = checkout.Directory
		if recoverTurn {
			run.Directory = checkout.Directory
		}
	}
	if err = retry(ctx, func() error { return Flush(ctx, config.Store, config.Client, run.ID) }); err != nil {
		// A forced transfer can win while a voluntary handoff is draining. A
		// rejected append is safe to discard only after the gateway task confirms
		// the old execution no longer owns it.
		if gatewayclient.Retryable(err) || ctx.Err() != nil {
			return false, err
		}
		thread, readErr := retryValue(ctx, func() (*storage.Conversation, error) {
			return config.Client.Conversation(ctx, run.Project, run.ConversationID)
		})
		if readErr != nil {
			return false, readErr
		}
		if thread.TaskID == "" {
			return false, err
		}
		task, readErr := retryValue(ctx, func() (*storage.Task, error) {
			return config.Client.Task(ctx, run.Project, thread.TaskID)
		})
		if readErr != nil {
			return false, readErr
		}
		if task.OwnerOrigin == nil || *task.OwnerOrigin != run.Owner {
			if cancelErr := config.Store.CancelWorkerHandoff(ctx, run.ID, staged.Owner, staged.Generation, staged.OperationID); cancelErr != nil {
				return false, cancelErr
			}
			if discardErr := config.Store.DiscardFencedWorkerOutbox(ctx, run.ID, staged.Owner); discardErr != nil {
				return false, discardErr
			}
			return true, nil
		}
		return false, err
	}
	var transferred *storage.Task
	confirm := func() error {
		var confirmErr error
		transferred, confirmErr = config.Client.ConfirmTaskHandoff(ctx, run.Project, thread.TaskID, checkoutDirectory, request, run.Owner)
		return confirmErr
	}
	err = retry(ctx, confirm)
	if err != nil {
		if ctx.Err() != nil || gatewayclient.Retryable(err) {
			return false, err
		}
		// A transport can fail after the gateway commits. Re-read authoritative
		// state and replay the same operation ID before deciding the handoff was
		// rejected. ConfirmTaskHandoff is idempotent for this exact receipt.
		latest, readErr := retryValue(ctx, func() (*storage.Task, error) {
			return config.Client.Task(ctx, run.Project, thread.TaskID)
		})
		if readErr != nil {
			return false, readErr
		}
		if matchingHandoffReceipt(latest, request, *run) {
			if replayErr := retry(ctx, confirm); replayErr != nil {
				// The durable receipt is already authoritative even if its replay
				// response is unavailable or malformed.
				latest, readErr = retryValue(ctx, func() (*storage.Task, error) {
					return config.Client.Task(ctx, run.Project, thread.TaskID)
				})
				if readErr != nil || !matchingHandoffReceipt(latest, request, *run) {
					return false, replayErr
				}
			}
			if err = config.Store.FinishWorkerHandoff(ctx, run.ID, staged.Owner, staged.Generation, staged.OperationID); err != nil {
				return false, err
			}
			return true, nil
		}
		if latest.OwnerOrigin != nil && *latest.OwnerOrigin != run.Owner {
			// Another transfer won. This old execution is fenced; keep it from
			// resuming even though the staged operation itself did not commit.
			if err = config.Store.CancelWorkerHandoff(ctx, run.ID, staged.Owner, staged.Generation, staged.OperationID); err != nil {
				return false, err
			}
			if err = config.Store.DiscardFencedWorkerOutbox(ctx, run.ID, staged.Owner); err != nil {
				return false, err
			}
			return true, nil
		}
		// The gateway definitely rejected this operation while the sender still
		// owns the task. Release the barrier and leave a durable explanation for
		// the sender's next turn.
		return cancelStagedHandoff(ctx, config, run, staged, "the handoff was not completed: "+err.Error())
	}
	if transferred == nil || !matchingHandoffReceipt(transferred, request, *run) {
		return false, fmt.Errorf("gateway returned a different task handoff receipt")
	}
	if err = config.Store.FinishWorkerHandoff(ctx, run.ID, staged.Owner, staged.Generation, staged.OperationID); err != nil {
		return false, err
	}
	return true, nil
}

func cancelStagedHandoff(ctx context.Context, config Config, run *storage.WorkerRun, staged *storage.WorkerHandoff, reason string) (bool, error) {
	if err := config.Store.CancelWorkerHandoff(ctx, run.ID, staged.Owner, staged.Generation, staged.OperationID); err != nil {
		return false, err
	}
	if run.NativeSessionID != "" {
		if _, err := config.Store.QueueWorkerEvent(ctx, run.ID, conversation.Event{Kind: "local_error", SessionID: run.NativeSessionID, Text: reason}); err != nil {
			return false, err
		}
		if err := retry(ctx, func() error { return Flush(ctx, config.Store, config.Client, run.ID) }); err != nil {
			return false, err
		}
	}
	return false, nil
}

func matchingHandoffReceipt(task *storage.Task, request gatewayclient.TaskHandoffRequest, run storage.WorkerRun) bool {
	// Handoffs retain the exact operation receipt even after the recipient
	// adopts a fresh execution instance or the task is handed off again.
	return task != nil && task.Handoff != nil &&
		task.Handoff.OperationID == request.Proof.OperationID && task.Handoff.Previous == run.Owner &&
		task.Handoff.PublishedCommit == request.Proof.Commit
}
