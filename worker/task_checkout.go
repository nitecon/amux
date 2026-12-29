package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nitecon/amux/config"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/tasks/submission"
	"github.com/nitecon/amux/worker/identity/agent"
	"github.com/nitecon/amux/worktrees"
	"github.com/rs/zerolog/log"
)

type taskCheckoutRepository interface {
	MainCheckoutDirectory(context.Context) (string, error)
	RepositoryExceedsLimit(context.Context, int64) (bool, error)
	RemoteDefaultBranch(context.Context) (string, error)
	ValidatePushRepository(context.Context, string) error
	ValidateTaskBranch(context.Context, string) error
	EnsureTaskCheckout(context.Context, worktrees.TaskCheckoutRequest) (*os.File, error)
	AdoptTaskCheckout(context.Context, worktrees.TaskCheckoutRequest, error) (*os.File, error)
}

type taskCheckoutOps struct {
	resolve    presenceCheckoutResolver
	repository func(string) taskCheckoutRepository
}

func (ops taskCheckoutOps) resolveCheckout(ctx context.Context, directory string) (projectid.Identity, error) {
	if ops.resolve != nil {
		return ops.resolve(ctx, directory)
	}
	return projectid.ResolveCheckout(ctx, directory)
}

func (ops taskCheckoutOps) openRepository(directory string) taskCheckoutRepository {
	if ops.repository != nil {
		return ops.repository(directory)
	}
	return worktrees.New(directory)
}

// taskCheckout opens the checkout shared by all native worker entry points.
func (ops taskCheckoutOps) taskCheckout(ctx context.Context, client *gatewayclient.Client, run *storage.WorkerRun, reserved *os.File, followUp bool) (*os.File, error) {
	return ops.taskCheckoutRecovered(ctx, client, run, reserved, followUp, false)
}

func (ops taskCheckoutOps) taskCheckoutRecovered(ctx context.Context, client *gatewayclient.Client, run *storage.WorkerRun, reserved *os.File, followUp, recovered bool) (*os.File, error) {
	conversation, err := retryValue(ctx, func() (*storage.Conversation, error) {
		return client.Conversation(ctx, run.Project, run.ConversationID)
	})
	if err != nil || conversation == nil || conversation.TaskID == "" {
		return nil, err
	}
	ownedFollowUp := matchesRecoveredFollowUp(run, conversation, recovered)
	if followUp {
		if !ownedFollowUp {
			return nil, storage.ErrTaskOwnership
		}
		task, err := client.Task(ctx, run.Project, conversation.TaskID)
		if err != nil {
			return nil, err
		}
		if !storage.IsActiveTaskStatus(task.Status) {
			// A follow-up continues the authenticated conversation without
			// reclaiming its task. It still needs the same execution checkout.
			project, err := checkoutProject(ctx, client, run.Project)
			if err != nil || project == nil {
				return nil, err
			}
			return ops.provisionTaskCheckout(ctx, client, run, project, task, reserved, true)
		}
	}
	return ops.waitForRecoveredTaskCheckout(ctx, client, run, conversation.TaskID, reserved, ownedFollowUp, recovered)
}

func matchesSavedFollowUp(run *storage.WorkerRun, conversation *storage.Conversation) bool {
	return matchesRecoveredFollowUp(run, conversation, false)
}

func matchesRecoveredFollowUp(run *storage.WorkerRun, conversation *storage.Conversation, recovered bool) bool {
	return conversation != nil && conversation.Owner == run.Owner &&
		conversation.Generation == run.ThreadGeneration && (run.NativeSessionID != "" || recovered) &&
		conversation.NativeSessionID == run.NativeSessionID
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

func (ops taskCheckoutOps) reserveLargeCheckout(ctx context.Context, client *gatewayclient.Client, projectID, directory, taskID string, actor agent.Origin) (*os.File, error) {
	if taskID != "" {
		task, err := client.Task(ctx, projectID, taskID)
		if err != nil {
			return nil, err
		}
		if task.Kind == "delegated" && task.DelegationReady {
			return nil, nil
		}
	}
	project, err := checkoutProject(ctx, client, projectID)
	if err != nil || project == nil {
		return nil, err
	}
	checkout, err := ops.resolveCheckout(ctx, directory)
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
	large, err := ops.observeCheckoutSize(ctx, client, project, checkout, actor)
	if err != nil {
		return nil, err
	}
	if !large && (binding == nil || !binding.LargeRepository) {
		return nil, nil
	}
	main, err := ops.openRepository(checkout.Directory).MainCheckoutDirectory(ctx)
	if err != nil {
		return nil, err
	}
	return worktrees.New(main).LockCheckout()
}

func (ops taskCheckoutOps) observeCheckoutSize(ctx context.Context, client *gatewayclient.Client, project *storage.ProjectOverview, checkout projectid.Identity, actor agent.Origin) (bool, error) {
	if project.LargeRepository {
		return true, nil
	}
	large, err := ops.openRepository(checkout.Directory).RepositoryExceedsLimit(ctx, config.Get().MaxRepositoryBytes)
	if err != nil || !large {
		return large, err
	}
	return true, client.ObserveLargeRepository(ctx, project.Ident, checkout.Upstream, actor)
}

func (ops taskCheckoutOps) waitForTaskCheckout(ctx context.Context, client *gatewayclient.Client, run *storage.WorkerRun, taskID string, reserved *os.File, ownedFollowUp bool) (*os.File, error) {
	return ops.waitForRecoveredTaskCheckout(ctx, client, run, taskID, reserved, ownedFollowUp, false)
}

func (ops taskCheckoutOps) waitForRecoveredTaskCheckout(ctx context.Context, client *gatewayclient.Client, run *storage.WorkerRun, taskID string, reserved *os.File, ownedFollowUp, recovered bool) (*os.File, error) {
	lastQuestion := ""
	lastBlock := ""
	for {
		if ownedFollowUp {
			conversation, err := retryValue(ctx, func() (*storage.Conversation, error) {
				return client.Conversation(ctx, run.Project, run.ConversationID)
			})
			if err != nil {
				return nil, err
			}
			if !matchesRecoveredFollowUp(run, conversation, recovered) || conversation.TaskID != taskID {
				return nil, storage.ErrTaskOwnership
			}
		}
		task, err := retryValue(ctx, func() (*storage.Task, error) {
			return client.Task(ctx, run.Project, taskID)
		})
		if err != nil {
			return nil, err
		}
		if task.ID != taskID {
			return nil, fmt.Errorf("worker checkout task does not match its conversation")
		}
		if task.Status == "done" || task.Status == "cancelled" {
			return nil, errPoolTaskFinished
		}
		inspection := task.Kind == "delegated" && task.DelegationReady
		var project *storage.ProjectOverview
		if !inspection {
			project, err = retryValue(ctx, func() (*storage.ProjectOverview, error) {
				return checkoutProject(ctx, client, run.Project)
			})
			if err != nil || project == nil {
				return nil, err
			}
		}
		if task.OwnerOrigin == nil || *task.OwnerOrigin != run.Owner || !storage.IsActiveTaskStatus(task.Status) {
			return nil, storage.ErrTaskOwnership
		}
		checkoutQuestion := false
		if task.WaitingOnUser {
			questions, err := client.OpenProjectTaskQuestions(ctx, run.Project)
			if err != nil {
				return nil, err
			}
			for _, question := range questions {
				if question.TaskID == task.ID && question.ProjectIdent == task.ProjectIdent && question.IsCheckoutBlockQuestion() {
					checkoutQuestion = true
					break
				}
			}
		}
		if task.WaitingOnUser && !checkoutQuestion && (!inspection || task.CheckoutBlock == nil) {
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
		var lease *os.File
		attempt := *run
		if inspection {
			if reserved != nil {
				_ = reserved.Close()
				reserved = nil
			}
		} else {
			lease, err = ops.provisionTaskCheckout(ctx, client, &attempt, project, task, reserved, ownedFollowUp)
		}
		if err == nil {
			if task.CheckoutBlock != nil || checkoutQuestion {
				if err := client.SetTaskCheckoutBlock(ctx, run.Project, taskID, run.Owner, ""); err != nil {
					if lease != nil {
						_ = lease.Close()
					}
					return nil, err
				}
			}
			if task.WaitingOnUser {
				if lease != nil {
					_ = lease.Close()
				}
				if reserved != nil {
					_ = reserved.Close()
				}
				reserved = nil
				continue
			}
			run.Directory, run.LargeRepository = attempt.Directory, attempt.LargeRepository
			run.RequiredCommit, run.HandoffCommit = attempt.RequiredCommit, attempt.HandoffCommit
			return lease, nil
		}
		if ctx.Err() != nil {
			return lease, err
		}
		if reserved != nil {
			_ = reserved.Close()
			reserved = nil
		}
		if reason := err.Error(); !checkoutQuestion && reason != lastBlock {
			if blockErr := client.SetTaskCheckoutBlock(ctx, run.Project, taskID, run.Owner, reason); blockErr != nil {
				log.Warn().Str("task", taskID).Err(blockErr).Msg("could not record checkout prerequisite")
			} else {
				lastBlock = reason
			}
		}
		question := storage.CheckoutBlockQuestion(err.Error())
		// A checkout held by another run frees itself, so the user has nothing to decide.
		if !task.WaitingOnUser && question != lastQuestion && !gatewayclient.Retryable(err) &&
			!errors.Is(err, storage.ErrTaskCheckoutPrerequisite) && !errors.Is(err, storage.ErrTaskCheckoutEvidence) &&
			!errors.Is(err, worktrees.ErrCheckoutInUse) {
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

func (ops taskCheckoutOps) provisionTaskCheckout(ctx context.Context, client *gatewayclient.Client, run *storage.WorkerRun, project *storage.ProjectOverview, task *storage.Task, reserved *os.File, ownedFollowUp bool) (*os.File, error) {
	checkout, err := ops.resolveCheckout(ctx, run.Directory)
	if err != nil {
		return nil, err
	}
	if err := projectid.ValidateBinding(project.Kind, project.CanonicalRemote, checkout); err != nil {
		return nil, err
	}
	repository := ops.openRepository(checkout.Directory)
	large, err := ops.observeCheckoutSize(ctx, client, project, checkout, run.Owner)
	if err != nil {
		return nil, err
	}
	if large {
		main, err := repository.MainCheckoutDirectory(ctx)
		if err != nil {
			return nil, err
		}
		if main != checkout.Directory {
			checkout, err = ops.resolveCheckout(ctx, main)
			if err != nil {
				return nil, err
			}
			if err := projectid.ValidateBinding(project.Kind, project.CanonicalRemote, checkout); err != nil {
				return nil, err
			}
			repository = ops.openRepository(checkout.Directory)
		}
	}
	// Explicit push URLs must point at the same repository as fetch URLs.
	if err := repository.ValidatePushRepository(ctx, checkout.Upstream); err != nil {
		return nil, err
	}
	currentDefault, err := repository.RemoteDefaultBranch(ctx)
	if err != nil {
		return nil, err
	}
	binding, err := client.TaskCheckoutBinding(ctx, run.Project, task.ID)
	if err != nil {
		return nil, err
	}
	// The gateway accepts a checkout binding only from the owner of an active
	// task. A follow-up on a finished task works in the same checkout without
	// recording one.
	active := storage.IsActiveTaskStatus(task.Status)
	settings := config.Get()
	if binding == nil || large && !binding.LargeRepository {
		prefix := ""
		branch := currentDefault
		if !large {
			path, err := nativeWorkPreferencesPath(settings.WorkPreferences)
			if err != nil {
				return nil, err
			}
			preferences, err := submission.LoadPreferences(path)
			if err != nil {
				return nil, err
			}
			prefix = strings.TrimSpace(preferences.BranchPrefix)
			branch = prefix + task.ID
		}
		if err := repository.ValidateTaskBranch(ctx, branch); err != nil {
			return nil, err
		}
		newBinding := storage.TaskCheckoutBinding{
			Repository: checkout.Upstream, Remote: "origin", DefaultBranch: currentDefault,
			Branch: branch, Prefix: prefix, LargeRepository: large,
		}
		if active {
			binding, err = client.BindTaskCheckout(ctx, run.Project, task.ID, newBinding, run.Owner)
			if err != nil {
				return nil, err
			}
		} else {
			newBinding.BaseBranch = currentDefault
			binding = &newBinding
		}
	} else if binding.BaseBranch == "" {
		if active {
			binding, err = client.BindTaskCheckout(ctx, run.Project, task.ID, *binding, run.Owner)
			if err != nil {
				return nil, err
			}
		} else {
			binding.BaseBranch = currentDefault
		}
	}
	if binding == nil || binding.Repository != checkout.Upstream || binding.Remote != "origin" {
		return nil, fmt.Errorf("checkout does not match the recorded task repository")
	}
	if binding.DefaultBranch != currentDefault {
		return nil, fmt.Errorf("origin default branch changed from %q to %q", binding.DefaultBranch, currentDefault)
	}
	path := checkout.Directory
	var lease *os.File
	if binding.LargeRepository {
		if reserved == nil {
			lease, err = worktrees.New(path).LockCheckout()
		}
		run.RequiredCommit = binding.RequiredCommit
		if task.Handoff != nil {
			run.HandoffCommit = task.Handoff.PublishedCommit
		}
	} else {
		request := worktrees.TaskCheckoutRequest{
			Path: checkout.Directory, Branch: binding.Branch,
			BaseBranch: binding.BaseBranch, BaseCommit: binding.RequiredCommit,
			Published:     binding.Published,
			OwnedFollowUp: ownedFollowUp,
		}
		if task.Handoff != nil && binding.Published {
			request.HandoffID = task.Handoff.OperationID
			request.HandoffCommit = task.Handoff.PublishedCommit
		}
		request.ExactBase = slices.Contains(task.Labels, "task-review")
		request.DeferPublication = request.ExactBase
		// Completed work is pushed to the default branch, also when the task started
		// from the branch of an unfinished parent.
		request.BaseFallback = binding.DefaultBranch
		if request.ExactBase {
			if binding.RequiredCommit != "" {
				request.RecoveryBranch, request.RecoveryCommit = binding.BaseBranch, binding.RequiredCommit
			}
		}
		if task.Handoff != nil && task.Handoff.PublishedCommit != "" {
			request.RecoveryBranch, request.RecoveryCommit = binding.IntegrationTarget, task.Handoff.PublishedCommit
		}
		var root string
		root, err = worktrees.WorktreeRoot(settings.ProjectsDirectory, settings.WorktreesDirectory)
		if err != nil {
			return nil, err
		}
		request.Path, err = worktrees.TaskWorktreePath(root, run.Project, task.ID)
		if err != nil {
			return nil, err
		}
		if err := os.MkdirAll(filepath.Dir(request.Path), 0700); err != nil {
			if settings.WorktreesDirectory != "" || settings.ProjectsDirectory == "" {
				return nil, err
			}
			root, err = worktrees.WorktreeRoot("", "")
			if err != nil {
				return nil, err
			}
			request.Path, err = worktrees.TaskWorktreePath(root, run.Project, task.ID)
			if err != nil {
				return nil, err
			}
		}
		path = request.Path
		lease, err = repository.EnsureTaskCheckout(ctx, request)
		if err != nil {
			// Amux owns the worktree, so the agent starts in what is there and is
			// told what Amux found.
			lease, err = repository.AdoptTaskCheckout(ctx, request, err)
		}
	}
	if err != nil {
		return nil, err
	}
	// An adopted worktree was not published; the agent resolves its state first.
	if active && !binding.Published && (binding.LargeRepository || worktrees.New(path).CheckoutNote(ctx) == "") {
		binding.Published = true
		if _, err := client.BindTaskCheckout(ctx, run.Project, task.ID, *binding, run.Owner); err != nil {
			if lease != nil {
				err = errors.Join(err, lease.Close())
			}
			return nil, err
		}
	}
	run.Directory = path
	run.LargeRepository = binding.LargeRepository
	return lease, nil
}
