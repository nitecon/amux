package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gatewayclient"
	"github.com/nitecon/amux/identity/agent"
	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worksubmission"
	"github.com/rs/zerolog/log"
)

// taskCheckout opens the checkout shared by all native worker entry points.
func taskCheckout(ctx context.Context, client *gatewayclient.Client, run *storage.WorkerRun, reserved *os.File) (*os.File, error) {
	conversation, err := retryValue(ctx, func() (*storage.Conversation, error) {
		return client.Conversation(ctx, run.Project, run.ConversationID)
	})
	if err != nil || conversation == nil || conversation.TaskID == "" {
		return nil, err
	}
	return waitForTaskCheckout(ctx, client, run, conversation.TaskID, reserved)
}

func checkoutProject(ctx context.Context, client *gatewayclient.Client, projectID string) (*storage.ProjectOverview, error) {
	projects, err := client.Projects(ctx)
	if err != nil {
		return nil, err
	}
	for _, project := range projects {
		if project.Ident == projectID && project.CanonicalRemote != nil {
			return &project, nil
		}
	}
	return nil, nil
}

func reserveLargeCheckout(ctx context.Context, client *gatewayclient.Client, projectID, directory, taskID string, actor agent.Origin) (*os.File, error) {
	project, err := checkoutProject(ctx, client, projectID)
	if err != nil || project == nil {
		return nil, err
	}
	checkout, err := projectid.ResolveCheckout(ctx, directory)
	if err != nil {
		return nil, err
	}
	if err := projectid.ValidateBinding(project.Kind, project.CanonicalRemote, checkout); err != nil {
		return nil, err
	}
	var binding *storage.TaskCheckoutBinding
	if taskID != "" {
		binding, err = client.TaskCheckoutBinding(ctx, projectID, taskID)
		if err != nil {
			return nil, err
		}
	}
	large, err := observeCheckoutSize(ctx, client, project, checkout, actor)
	if err != nil {
		return nil, err
	}
	if binding != nil {
		if !binding.LargeRepository {
			// An existing branch requires a checkout question if the project
			// crossed the limit. Allow the owner to report the blocked task.
			return nil, nil
		}
		return projectid.ReserveDefaultCheckout(ctx, checkout.Directory, binding.DefaultBranch)
	}
	if !large {
		return nil, nil
	}
	branch, err := projectid.RemoteDefaultBranch(ctx, checkout.Directory)
	if err != nil {
		return nil, err
	}
	return projectid.ReserveDefaultCheckout(ctx, checkout.Directory, branch)
}

func observeCheckoutSize(ctx context.Context, client *gatewayclient.Client, project *storage.ProjectOverview, checkout projectid.Identity, actor agent.Origin) (bool, error) {
	if project.LargeRepository {
		return true, nil
	}
	large, err := projectid.RepositoryExceedsLimit(ctx, checkout.Directory, config.Get().MaxRepositoryBytes)
	if err != nil || !large {
		return large, err
	}
	return true, client.ObserveLargeRepository(ctx, project.Ident, checkout.Upstream, actor)
}

func waitForTaskCheckout(ctx context.Context, client *gatewayclient.Client, run *storage.WorkerRun, taskID string, reserved *os.File) (*os.File, error) {
	lastQuestion := ""
	lastBlock := ""
	for {
		project, err := retryValue(ctx, func() (*storage.ProjectOverview, error) {
			return checkoutProject(ctx, client, run.Project)
		})
		if err != nil || project == nil {
			return nil, err
		}
		task, err := client.Task(ctx, run.Project, taskID)
		if err != nil {
			return nil, err
		}
		if task.ID != taskID {
			return nil, fmt.Errorf("worker checkout task does not match its conversation")
		}
		if task.WaitingOnUser {
			if reserved != nil {
				_ = reserved.Close()
				reserved = nil
			}
			lastQuestion = ""
			if err := pause(ctx, 5*time.Second); err != nil {
				return nil, err
			}
			continue
		}
		lease, err := provisionTaskCheckout(ctx, client, run, project, task, reserved)
		if err == nil {
			if task.CheckoutBlock != nil && task.OwnerOrigin != nil && *task.OwnerOrigin == run.Owner && storage.IsActiveTaskStatus(task.Status) {
				if err := client.SetTaskCheckoutBlock(ctx, run.Project, taskID, run.Owner, ""); err != nil {
					if lease != nil {
						_ = lease.Close()
					}
					return nil, err
				}
			}
			return lease, nil
		}
		if ctx.Err() != nil {
			return lease, err
		}
		if reserved != nil {
			_ = reserved.Close()
			reserved = nil
		}
		// Follow-up sessions may resume a closed conversation for a late message.
		// They must never reassign or reopen its task when checkout is blocked.
		if task.OwnerOrigin == nil || *task.OwnerOrigin != run.Owner || !storage.IsActiveTaskStatus(task.Status) {
			return nil, err
		}
		if reason := err.Error(); reason != lastBlock {
			if blockErr := client.SetTaskCheckoutBlock(ctx, run.Project, taskID, run.Owner, reason); blockErr != nil {
				log.Warn().Str("task", taskID).Err(blockErr).Msg("could not record checkout prerequisite")
			} else {
				lastBlock = reason
			}
		}
		question := fmt.Sprintf("I cannot start work because the checkout is blocked. %s. Can you resolve this checkout issue?", err)
		if !task.WaitingOnUser && question != lastQuestion && !gatewayclient.Retryable(err) {
			if _, askErr := client.AskTaskQuestion(ctx, run.Project, task.ID, question, nil, &run.Owner); askErr == nil {
				lastQuestion = question
			} else {
				log.Warn().Str("task", taskID).Err(askErr).Msg("could not report checkout block")
			}
		}
		if err := pause(ctx, 5*time.Second); err != nil {
			return nil, err
		}
	}
}

func provisionTaskCheckout(ctx context.Context, client *gatewayclient.Client, run *storage.WorkerRun, project *storage.ProjectOverview, task *storage.Task, reserved *os.File) (*os.File, error) {
	checkout, err := projectid.ResolveCheckout(ctx, run.Directory)
	if err != nil {
		return nil, err
	}
	if err := projectid.ValidateBinding(project.Kind, project.CanonicalRemote, checkout); err != nil {
		return nil, err
	}
	// Explicit push URLs must point at the same repository as fetch URLs.
	if err := projectid.ValidatePushRepository(ctx, checkout.Directory, checkout.Upstream); err != nil {
		return nil, err
	}
	currentDefault, err := projectid.RemoteDefaultBranch(ctx, checkout.Directory)
	if err != nil {
		return nil, err
	}
	binding, err := client.TaskCheckoutBinding(ctx, run.Project, task.ID)
	if err != nil {
		return nil, err
	}
	settings := config.Get()
	large, err := observeCheckoutSize(ctx, client, project, checkout, run.Owner)
	if err != nil {
		return nil, err
	}
	if binding == nil {
		prefix := ""
		branch := currentDefault
		if !large {
			path, err := nativeWorkPreferencesPath(settings.WorkPreferences)
			if err != nil {
				return nil, err
			}
			preferences, err := worksubmission.LoadPreferences(path)
			if err != nil {
				return nil, err
			}
			prefix = strings.TrimSpace(preferences.BranchPrefix)
			branch = prefix + task.ID
		}
		if err := projectid.ValidateTaskBranch(ctx, checkout.Directory, branch); err != nil {
			return nil, err
		}
		newBinding := storage.TaskCheckoutBinding{
			Repository: checkout.Upstream, Remote: "origin", DefaultBranch: currentDefault,
			Branch: branch, Prefix: prefix, LargeRepository: large,
		}
		binding, err = client.BindTaskCheckout(ctx, run.Project, task.ID, newBinding, run.Owner)
		if err != nil {
			return nil, err
		}
	}
	if binding == nil || binding.Repository != checkout.Upstream || binding.Remote != "origin" {
		return nil, fmt.Errorf("checkout does not match the recorded task repository")
	}
	if large && !binding.LargeRepository {
		return nil, fmt.Errorf("the project now exceeds the worktree size limit; task branch %q needs to be resolved before work can continue on %q", binding.Branch, binding.DefaultBranch)
	}
	if binding.DefaultBranch != currentDefault {
		return nil, fmt.Errorf("origin default branch changed from %q to %q", binding.DefaultBranch, currentDefault)
	}
	request := projectid.TaskCheckoutRequest{
		Directory: checkout.Directory, Path: checkout.Directory, Branch: binding.Branch,
		BaseBranch: binding.DefaultBranch, Published: binding.Published, LargeRepository: binding.LargeRepository,
	}
	if task.Handoff != nil && binding.Published {
		request.HandoffID = task.Handoff.OperationID
		request.HandoffCommit = task.Handoff.PublishedCommit
		request.ForcedHandoff = task.Handoff.Forced
	}
	if task.MergePending && task.Submission != nil && !binding.LargeRepository {
		request.IntegrationCommit = task.Submission.Commit
		request.IntegrationTarget = task.Submission.Target
	}
	if task.CheckoutBaseBranch != "" {
		request.BaseBranch = task.CheckoutBaseBranch
	} else if !binding.LargeRepository && task.Parent != nil && task.Parent.ProjectIdent == run.Project && !binding.Published {
		parent, err := client.TaskCheckoutBinding(ctx, run.Project, task.Parent.ID)
		if err != nil {
			return nil, err
		}
		if parent == nil || !parent.Published || parent.Repository != binding.Repository {
			return nil, fmt.Errorf("parent task %s has no published checkout branch", task.Parent.ID)
		}
		request.BaseBranch = parent.Branch
	}
	request.BaseCommit = task.CheckoutCommit
	if !binding.LargeRepository {
		root, err := projectid.WorktreeRoot(settings.ProjectsDirectory, settings.WorktreesDirectory)
		if err != nil {
			return nil, err
		}
		request.Path, err = projectid.TaskWorktreePath(root, run.Project, task.ID)
		if err != nil {
			return nil, err
		}
		if err := os.MkdirAll(filepath.Dir(request.Path), 0700); err != nil {
			if settings.WorktreesDirectory != "" || settings.ProjectsDirectory == "" {
				return nil, err
			}
			root, err = projectid.WorktreeRoot("", "")
			if err != nil {
				return nil, err
			}
			request.Path, err = projectid.TaskWorktreePath(root, run.Project, task.ID)
			if err != nil {
				return nil, err
			}
		}
	}
	var lease *os.File
	if request.LargeRepository && reserved != nil {
		err = projectid.UpdateReservedDefaultCheckout(ctx, request, reserved)
	} else {
		lease, err = projectid.EnsureTaskCheckout(ctx, request)
	}
	if err != nil {
		return nil, err
	}
	if !binding.Published {
		binding.Published = true
		if _, err := client.BindTaskCheckout(ctx, run.Project, task.ID, *binding, run.Owner); err != nil {
			if lease != nil {
				err = errors.Join(err, lease.Close())
			}
			return nil, err
		}
	}
	run.Directory = request.Path
	run.LargeRepository = binding.LargeRepository
	return lease, nil
}
