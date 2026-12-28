package worktrees

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/nitecon/amux/desktop/hidewindow"
	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
	"github.com/rs/zerolog/log"
)

// CleanupClient is the gateway surface needed to reconcile managed worktrees.
type CleanupClient interface {
	Task(context.Context, string, string) (*storage.Task, error)
	TaskSubtasks(context.Context, string, string) ([]storage.Task, error)
	Conversation(context.Context, string, string) (*storage.Conversation, error)
	TaskCheckoutBinding(context.Context, string, string) (*storage.TaskCheckoutBinding, error)
}

// CleanupOptions contains host and gateway state used only during cleanup.
type CleanupOptions struct {
	Client  CleanupClient
	Root    string
	Project string
	Run     storage.WorkerRun
}

// Cleanup removes completed, remotely recoverable worktrees. Open tasks and
// parents with open descendants are retained. A closed task's worktree that
// holds unpublished work is kept and logged; no task is asked about it.
func (w *Worktrees) Cleanup(ctx context.Context, options CleanupOptions) error {
	if w == nil || options.Client == nil || options.Root == "" || options.Project == "" || w.directory == "" {
		return fmt.Errorf("worktree cleanup requires client, root, project and checkout")
	}
	projectRoot := filepath.Join(options.Root, options.Project)
	var errs []error
	entries, err := os.ReadDir(projectRoot)
	if os.IsNotExist(err) {
		return errors.Join(errs...)
	}
	if err != nil {
		return err
	}
	currentTask := ""
	if options.Run.Project == options.Project && options.Run.ConversationID != "" {
		conversation, lookupErr := options.Client.Conversation(ctx, options.Run.Project, options.Run.ConversationID)
		if lookupErr == nil && conversation != nil {
			currentTask = conversation.TaskID
		}
	}
	for _, entry := range entries {
		if !entry.IsDir() || entry.Name() == currentTask {
			continue
		}
		path, pathErr := TaskWorktreePath(options.Root, options.Project, entry.Name())
		if pathErr != nil || !New(path).IsManagedWorktree(ctx) {
			continue
		}
		removed, note, removeErr := w.removeCandidate(ctx, options, entry.Name(), path)
		if removeErr != nil {
			errs = append(errs, removeErr)
		}
		if !removed && note != "" {
			log.Warn().Ctx(ctx).Str("project", options.Project).Str("task_id", entry.Name()).Str("path", path).Msg(note)
		}
	}
	return errors.Join(errs...)
}

func (w *Worktrees) removeCandidate(ctx context.Context, options CleanupOptions, taskID, path string) (bool, string, error) {
	task, err := options.Client.Task(ctx, options.Project, taskID)
	if err != nil || task == nil {
		return false, "", err
	}
	completed := closed(task.Status)
	if completed {
		completed, err = w.closedTree(ctx, options, taskID)
		if err != nil {
			return false, "", err
		}
	}
	if !completed {
		return false, "", nil
	}
	// The checkout lease protects active providers; the mutation lock serializes
	// cleanup with provisioning and submissions.
	checkout := New(path)
	lease, err := checkout.LockCheckout()
	if err != nil {
		log.Debug().Str("path", path).Msg("cleanup waiting for worktree execution to finish")
		return false, "", nil
	}
	defer lease.Close()
	mutation, err := checkout.LockCheckoutMutation()
	if err != nil {
		log.Debug().Str("path", path).Msg("cleanup waiting for worktree Git operation to finish")
		return false, "", nil
	}
	defer mutation.Close()
	if !checkout.IsManagedWorktree(ctx) {
		return false, "", nil
	}
	mainGit, err := cleanupCommonGitDirectory(ctx, w.directory)
	if err != nil {
		return false, "", err
	}
	worktreeGit, err := cleanupCommonGitDirectory(ctx, path)
	if err != nil || filepath.Clean(mainGit) != filepath.Clean(worktreeGit) {
		return false, "", nil
	}
	// Re-read completion and children after taking both local locks.
	task, err = options.Client.Task(ctx, options.Project, taskID)
	if err != nil || task == nil {
		return false, "", err
	}
	completed = closed(task.Status)
	if completed {
		completed, err = w.closedTree(ctx, options, taskID)
		if err != nil {
			return false, "", err
		}
	}
	if !completed {
		return false, "", nil
	}
	if !checkout.IsManagedWorktree(ctx) {
		return false, "", nil
	}
	status, err := checkout.ReadWorktreeStatus(ctx)
	if err != nil {
		return false, "", err
	}
	if status.Changes != "" {
		return false, candidateNote(*task, path, "unpublished working-tree changes: "+status.Changes), nil
	}
	ignored, err := cleanupGit(ctx, path, "ls-files", "--others", "--ignored", "--exclude-standard", "--directory")
	if err != nil {
		return false, "", err
	}
	if ignored != "" {
		return false, candidateNote(*task, path, "ignored user files: "+ignored), nil
	}
	if err := w.recoverable(ctx, path, *task, options); err != nil {
		return false, candidateNote(*task, path, "commits are not recoverable from the remote"), nil
	}
	if _, err := cleanupGit(ctx, w.directory, "worktree", "remove", "--", path); err != nil {
		return false, "", err
	}
	return true, "", nil
}

func candidateNote(task storage.Task, path, reason string) string {
	return fmt.Sprintf("%s (%s), %s: %s", task.Title, task.ID, path, reason)
}

func (w *Worktrees) closedTree(ctx context.Context, options CleanupOptions, taskID string) (bool, error) {
	return w.closedTreeInProject(ctx, options, options.Project, taskID)
}

func (w *Worktrees) closedTreeInProject(ctx context.Context, options CleanupOptions, project, taskID string) (bool, error) {
	children, err := options.Client.TaskSubtasks(ctx, project, taskID)
	if err != nil {
		return false, err
	}
	for _, child := range children {
		if !closed(child.Status) {
			return false, nil
		}
		closedChildren, err := w.closedTreeInProject(ctx, options, child.ProjectIdent, child.ID)
		if err != nil || !closedChildren {
			return closedChildren, err
		}
	}
	return true, nil
}

func closed(status string) bool { return status == "done" || status == "cancelled" }

func (w *Worktrees) recoverable(ctx context.Context, path string, task storage.Task, options CleanupOptions) error {
	if err := noGitOperation(ctx, path); err != nil {
		return err
	}
	branch, err := cleanupGit(ctx, path, "branch", "--show-current")
	if err != nil || branch == "" {
		return fmt.Errorf("task branch has no upstream")
	}
	remote, err := cleanupGit(ctx, path, "config", "--get", "branch."+branch+".remote")
	if err != nil || remote == "" || remote == "." {
		return fmt.Errorf("task branch has no remote upstream")
	}
	mergeRef, err := cleanupGit(ctx, path, "config", "--get", "branch."+branch+".merge")
	if err != nil || !strings.HasPrefix(mergeRef, "refs/heads/") {
		return fmt.Errorf("task branch has no remote merge ref")
	}
	remoteTip, err := cleanupGit(ctx, path, "ls-remote", "--refs", remote, mergeRef)
	if err != nil {
		return err
	}
	sha, ref, ok := strings.Cut(remoteTip, "\t")
	if !ok || ref != mergeRef || !validCommit(sha) {
		return w.onRemoteTarget(ctx, path, task, options)
	}
	tracking := "refs/remotes/" + remote + "/" + strings.TrimPrefix(mergeRef, "refs/heads/")
	if _, err := cleanupGit(ctx, path, "fetch", "--no-tags", remote, "+"+mergeRef+":"+tracking); err != nil {
		return err
	}
	trackingTip, err := cleanupGit(ctx, path, "rev-parse", "--verify", tracking)
	if err != nil || trackingTip != sha {
		return fmt.Errorf("remote task branch moved during fetch")
	}
	if _, err := cleanupGit(ctx, path, "merge-base", "--is-ancestor", "HEAD", tracking); err != nil {
		// Finished work is pushed to the target branch, which leaves the remote
		// task branch at its base.
		return w.onRemoteTarget(ctx, path, task, options)
	}
	return nil
}

func noGitOperation(ctx context.Context, path string) error {
	for _, operation := range []string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "rebase-apply", "rebase-merge", "sequencer"} {
		gitPath, err := cleanupGit(ctx, path, "rev-parse", "--path-format=absolute", "--git-path", operation)
		if err != nil {
			return err
		}
		if _, err := os.Lstat(gitPath); !os.IsNotExist(err) {
			return fmt.Errorf("Git operation %s is in progress", operation)
		}
	}
	return nil
}

// onRemoteTarget accepts a checkout whose head is already on the remote base,
// target or default branch, so removing the worktree loses no commits.
func (w *Worktrees) onRemoteTarget(ctx context.Context, path string, task storage.Task, options CleanupOptions) error {
	binding, err := options.Client.TaskCheckoutBinding(ctx, options.Project, task.ID)
	if err != nil || binding == nil || binding.LargeRepository {
		return fmt.Errorf("task checkout binding is unavailable")
	}
	head, err := cleanupGit(ctx, path, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return err
	}
	if err := w.at(path).ValidatePushRepository(ctx, binding.Repository); err != nil {
		return err
	}
	for _, branch := range []string{binding.BaseBranch, binding.IntegrationTarget, binding.DefaultBranch} {
		if branch == "" {
			continue
		}
		if found, err := w.commitOnRemoteBranch(ctx, path, branch, head); err == nil && found {
			return nil
		}
	}
	return fmt.Errorf("commit %s is not on origin", head)
}

func cleanupGit(ctx context.Context, directory string, args ...string) (string, error) {
	gitArgs := append([]string{"-C", directory, "-c", "core.fsmonitor=false"}, args...)
	command := exec.CommandContext(ctx, "git", gitArgs...)
	hidewindow.Apply(command)
	output, err := command.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(output)))
	}
	return strings.TrimSpace(string(output)), nil
}

func cleanupCommonGitDirectory(ctx context.Context, directory string) (string, error) {
	path, err := cleanupGit(ctx, directory, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", err
	}
	return projectid.CanonicalDirectory(path)
}
