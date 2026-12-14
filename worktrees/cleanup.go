package worktrees

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/identity/agent"
	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
	"github.com/rs/zerolog/log"
)

// worktreeTimeout bounds the Git and gateway work for one worktree or branch, so
// one slow checkout cannot consume the whole host pass.
var worktreeTimeout = time.Minute

// CleanupClient is the gateway surface needed to reconcile managed worktrees.
type CleanupClient interface {
	Task(context.Context, string, string) (*storage.Task, error)
	TaskSubtasks(context.Context, string, string) ([]storage.Task, error)
	Conversation(context.Context, string, string) (*storage.Conversation, error)
	TaskCheckoutBinding(context.Context, string, string) (*storage.TaskCheckoutBinding, error)
	PendingTaskBranchRetirements(context.Context, string) ([]storage.TaskBranchRetirement, error)
	BeginTaskBranchRetirement(context.Context, string, string, string, string) (*storage.TaskBranchRetirement, error)
	FinishTaskBranchRetirement(context.Context, string, string, string, string, bool) error
	OpenTaskQuestions(context.Context) ([]storage.TaskQuestion, error)
	AskTaskQuestion(context.Context, string, string, string, []string, *agent.Origin) (json.RawMessage, error)
}

// CleanupOptions contains host and gateway state used only during cleanup.
type CleanupOptions struct {
	Client         CleanupClient
	Root           string
	Project        string
	Slots          int
	ManagedCount   int
	Run            storage.WorkerRun
	RetireBranches bool
}

// Cleanup removes completed, remotely recoverable worktrees. Open tasks and
// parents with open descendants are retained even at the local pressure threshold.
func (w *Worktrees) Cleanup(ctx context.Context, options CleanupOptions) error {
	if w == nil || options.Client == nil || options.Root == "" || options.Project == "" || w.directory == "" {
		return fmt.Errorf("worktree cleanup requires client, root, project and checkout")
	}
	projectRoot := filepath.Join(options.Root, options.Project)
	var errs []error
	if options.RetireBranches {
		if err := w.retireCompletedBranches(ctx, options); err != nil {
			errs = append(errs, err)
		}
	}
	entries, err := os.ReadDir(projectRoot)
	if os.IsNotExist(err) {
		return errors.Join(errs...)
	}
	if err != nil {
		return err
	}
	managed := options.ManagedCount
	if managed == 0 {
		// Best-effort count for pressure only; the loop below reports any
		// worktree whose inspection fails, with its path and Git operation.
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			path, pathErr := TaskWorktreePath(options.Root, options.Project, entry.Name())
			if pathErr == nil && New(path).IsManagedWorktree(ctx) {
				managed++
			}
		}
	}
	pressure := pressureReached(managed, options.Slots)
	currentTask := ""
	if options.Run.Project == options.Project && options.Run.ConversationID != "" {
		conversation, lookupErr := options.Client.Conversation(ctx, options.Run.Project, options.Run.ConversationID)
		if lookupErr == nil && conversation != nil {
			currentTask = conversation.TaskID
		}
	}
	var retained []string
	for _, entry := range entries {
		if !entry.IsDir() || entry.Name() == currentTask {
			continue
		}
		if ctx.Err() != nil {
			errs = append(errs, fmt.Errorf("worktree cleanup in %s stopped before %s: %w", projectRoot, entry.Name(), ctx.Err()))
			break
		}
		path, pathErr := TaskWorktreePath(options.Root, options.Project, entry.Name())
		if pathErr != nil {
			continue
		}
		removed, note, removeErr := w.reconcileWorktree(ctx, options, entry.Name(), path)
		if removeErr != nil {
			errs = append(errs, fmt.Errorf("worktree %s: %w", path, removeErr))
		}
		if !removed && note != "" {
			retained = append(retained, note)
			log.Warn().Ctx(ctx).Str("project", options.Project).Str("task_id", entry.Name()).Str("path", path).Msg(note)
		}
	}
	if pressure && len(retained) > 0 {
		if err := w.askCleanupQuestion(ctx, options, projectRoot, retained); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (w *Worktrees) retireCompletedBranches(parent context.Context, options CleanupOptions) error {
	ctx, cancel := context.WithTimeout(parent, worktreeTimeout)
	refs, err := cleanupGit(ctx, w.directory, "ls-remote", "--heads", "origin")
	cancel()
	if err != nil {
		return fmt.Errorf("checkout %s: %w", w.directory, err)
	}
	branches := map[string]string{}
	for _, line := range strings.Split(refs, "\n") {
		_, ref, ok := strings.Cut(line, "\t")
		branch, isBranch := strings.CutPrefix(ref, "refs/heads/")
		if !ok || !isBranch || len(branch) < 36 {
			continue
		}
		taskSuffix := branch[len(branch)-36:]
		id, parseErr := uuid.Parse(taskSuffix)
		if parseErr == nil && id.String() == taskSuffix {
			branches[id.String()] = branch
		}
	}
	ctx, cancel = context.WithTimeout(parent, worktreeTimeout)
	pending, err := options.Client.PendingTaskBranchRetirements(ctx, options.Project)
	cancel()
	if err != nil {
		return fmt.Errorf("checkout %s: load pending branch retirements: %w", w.directory, err)
	}
	for _, item := range pending {
		branches[item.TaskID] = item.Branch
	}
	lease, err := New(w.directory).LockCheckout()
	if err != nil {
		return nil
	}
	defer lease.Close()
	mutation, err := New(w.directory).LockCheckoutMutation()
	if err != nil {
		return nil
	}
	defer mutation.Close()
	var errs []error
	for id, remoteBranch := range branches {
		if parent.Err() != nil {
			errs = append(errs, fmt.Errorf("branch retirement in %s stopped: %w", w.directory, parent.Err()))
			break
		}
		if err := w.retireCompletedBranch(parent, options, id, remoteBranch); err != nil {
			errs = append(errs, fmt.Errorf("task branch %s: %w", remoteBranch, err))
		}
	}
	return errors.Join(errs...)
}

// retireCompletedBranch gives one remote task branch its own deadline within the host pass.
func (w *Worktrees) retireCompletedBranch(parent context.Context, options CleanupOptions, id, remoteBranch string) error {
	ctx, cancel := context.WithTimeout(parent, worktreeTimeout)
	defer cancel()
	task, err := options.Client.Task(ctx, options.Project, id)
	if err != nil {
		return fmt.Errorf("load task: %w", err)
	}
	if task == nil || !eligibleForBranchRetirement(*task) {
		return nil
	}
	binding, err := options.Client.TaskCheckoutBinding(ctx, options.Project, id)
	if err != nil {
		return fmt.Errorf("load checkout binding: %w", err)
	}
	if binding == nil || binding.Branch != remoteBranch {
		return nil
	}
	closedTree, err := w.closedTree(ctx, options, task.ID)
	if err != nil {
		return fmt.Errorf("load subtasks: %w", err)
	}
	if !closedTree {
		return nil
	}
	// Recheck the durable completion record immediately before remote retirement.
	task, err = options.Client.Task(ctx, options.Project, id)
	if err != nil {
		return fmt.Errorf("reload task: %w", err)
	}
	if task == nil {
		return nil
	}
	closedTree, err = w.closedTree(ctx, options, task.ID)
	if err != nil {
		return fmt.Errorf("reload subtasks: %w", err)
	}
	if !closedTree || !eligibleForBranchRetirement(*task) {
		return nil
	}
	if err := w.retireBranch(ctx, options, *task); err != nil {
		return fmt.Errorf("retire: %w", err)
	}
	return nil
}

func pressureReached(worktrees, slots int) bool { return slots > 0 && worktrees >= 2*slots }

// reconcileWorktree gives one worktree its own deadline within the host pass.
func (w *Worktrees) reconcileWorktree(parent context.Context, options CleanupOptions, taskID, path string) (bool, string, error) {
	ctx, cancel := context.WithTimeout(parent, worktreeTimeout)
	defer cancel()
	if managed, err := New(path).managedWorktree(ctx); err != nil || !managed {
		return false, "", err
	}
	return w.removeCandidate(ctx, options, taskID, path)
}

func (w *Worktrees) removeCandidate(ctx context.Context, options CleanupOptions, taskID, path string) (bool, string, error) {
	task, err := options.Client.Task(ctx, options.Project, taskID)
	if err != nil {
		return false, "", fmt.Errorf("load task: %w", err)
	}
	if task == nil {
		return false, "", nil
	}
	completed := closed(task.Status)
	if completed {
		completed, err = w.closedTree(ctx, options, taskID)
		if err != nil {
			return false, "", fmt.Errorf("load subtasks: %w", err)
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
	if managed, err := checkout.managedWorktree(ctx); err != nil || !managed {
		return false, "", err
	}
	mainGit, err := cleanupCommonGitDirectory(ctx, w.directory)
	if err != nil {
		return false, "", err
	}
	worktreeGit, err := cleanupCommonGitDirectory(ctx, path)
	if err != nil && ctx.Err() != nil {
		return false, "", err
	}
	if err != nil || filepath.Clean(mainGit) != filepath.Clean(worktreeGit) {
		return false, "", nil
	}
	// Re-read completion and children after taking both local locks.
	task, err = options.Client.Task(ctx, options.Project, taskID)
	if err != nil {
		return false, "", fmt.Errorf("reload task: %w", err)
	}
	if task == nil {
		return false, "", nil
	}
	completed = closed(task.Status)
	if completed {
		completed, err = w.closedTree(ctx, options, taskID)
		if err != nil {
			return false, "", fmt.Errorf("reload subtasks: %w", err)
		}
	}
	if !completed {
		return false, "", nil
	}
	if managed, err := checkout.managedWorktree(ctx); err != nil || !managed {
		return false, "", err
	}
	status, err := checkout.ReadWorktreeStatus(ctx)
	if err != nil {
		return false, "", fmt.Errorf("git status: %w", err)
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
		// Only a completed check retains the worktree quietly; a Git or gateway
		// failure, or any check cut short by the deadline, fails the pass.
		if !errors.Is(err, errNotRecoverable) || ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) {
			return false, "", err
		}
		return false, candidateNote(*task, path, err.Error()), nil
	}
	if _, err := cleanupGit(ctx, w.directory, "worktree", "remove", "--", path); err != nil {
		return false, "", err
	}
	return true, "", nil
}

func (w *Worktrees) retireBranch(ctx context.Context, options CleanupOptions, task storage.Task) error {
	if !eligibleForBranchRetirement(task) {
		return nil
	}
	binding, err := options.Client.TaskCheckoutBinding(ctx, options.Project, task.ID)
	if err != nil {
		return err
	}
	if binding == nil || binding.LargeRepository || binding.Remote != "origin" || task.Submission.Remote != binding.Remote || binding.Branch == binding.DefaultBranch || binding.Branch != task.Submission.Branch {
		return nil
	}
	checkout := New(w.directory)
	if err := checkout.ValidatePushRepository(ctx, binding.Repository); err != nil {
		return err
	}
	if err := w.verifiedMergedTarget(ctx, task, binding); err != nil {
		return err
	}
	intent, err := options.Client.BeginTaskBranchRetirement(ctx, options.Project, task.ID, binding.Branch, task.Submission.Commit)
	if err != nil {
		return err
	}
	if intent != nil && intent.State == "completed" {
		return nil
	}
	if intent == nil || intent.State != "pending" {
		return fmt.Errorf("unexpected task branch retirement state")
	}
	err = checkout.DeleteTaskRemoteBranch(ctx, binding.Branch, task.Submission.Commit)
	if errors.Is(err, ErrTaskBranchMoved) {
		if cancelErr := options.Client.FinishTaskBranchRetirement(ctx, options.Project, task.ID, binding.Branch, task.Submission.Commit, false); cancelErr != nil {
			return errors.Join(err, cancelErr)
		}
		return err
	}
	if err != nil {
		return err
	} // Keep the durable fence for ambiguous failures; retry is idempotent.
	return options.Client.FinishTaskBranchRetirement(ctx, options.Project, task.ID, binding.Branch, task.Submission.Commit, true)
}

func eligibleForBranchRetirement(task storage.Task) bool {
	return task.Status == "done" && task.MergedCommit != "" && task.Submission != nil && !task.Submission.Large
}

func (w *Worktrees) verifiedMergedTarget(ctx context.Context, task storage.Task, binding *storage.TaskCheckoutBinding) error {
	target := task.Submission.Target
	if target == "" {
		target = binding.DefaultBranch
	}
	targets := []string{target}
	if binding.DefaultBranch != target {
		targets = append(targets, binding.DefaultBranch)
	}
	for _, branch := range targets {
		ref := "refs/heads/" + branch
		if _, err := cleanupGit(ctx, w.directory, "ls-remote", "--exit-code", "--refs", "origin", ref); err != nil {
			// Exit status 2 means the branch is absent; anything else is a failed lookup.
			if gitExited(err, 2) {
				continue
			}
			return err
		}
		tracking := "refs/remotes/origin/" + branch
		if _, err := cleanupGit(ctx, w.directory, "fetch", "--no-tags", "origin", "+"+ref+":"+tracking); err != nil {
			return err
		}
		_, err := cleanupGit(ctx, w.directory, "merge-base", "--is-ancestor", task.MergedCommit, tracking)
		if err == nil {
			return nil
		}
		// Exit status 1 means not an ancestor; anything else is a failed check.
		if !gitExited(err, 1) {
			return err
		}
	}
	return notRecoverable("recorded integration commit is not reachable from the live target or default branch")
}

func candidateNote(task storage.Task, path, reason string) string {
	return fmt.Sprintf("%s (%s), %s: %s", task.Title, task.ID, path, reason)
}

func (w *Worktrees) askCleanupQuestion(ctx context.Context, options CleanupOptions, projectRoot string, candidates []string) error {
	if options.Run.Owner.SessionID == "" {
		return nil
	}
	sort.Strings(candidates)
	question := "Amux cleanup at the configured worktree limit found candidates needing a decision:\n- " + strings.Join(candidates, "\n- ") + "\nChoose whether to preserve local work or publish/reconcile it so Amux can remove the worktree."
	if len(question) > 4000 {
		question = question[:4000] + "\nAdditional candidates were omitted; inspect managed worktrees under the configured worktree root."
	}
	fingerprint := sha256.Sum256([]byte(question))
	encoded := hex.EncodeToString(fingerprint[:])
	marker := filepath.Join(projectRoot, ".amux-cleanup-question")
	if previous, err := os.ReadFile(marker); err == nil && strings.TrimSpace(string(previous)) == encoded {
		return nil
	}
	conversation, err := options.Client.Conversation(ctx, options.Project, options.Run.ConversationID)
	if err != nil {
		return err
	}
	if conversation == nil || conversation.TaskID == "" {
		return nil
	}
	taskID := conversation.TaskID
	open, err := options.Client.OpenTaskQuestions(ctx)
	if err != nil {
		return err
	}
	for _, item := range open {
		if item.ProjectIdent == options.Project && item.TaskID == taskID && item.Question == question {
			return os.WriteFile(marker, []byte(encoded+"\n"), 0600)
		}
	}
	if _, err := options.Client.AskTaskQuestion(ctx, options.Project, taskID, question,
		[]string{"Keep these worktrees", "Publish or reconcile the work", "Review each candidate"}, &options.Run.Owner); err != nil {
		// A concurrent run may have created the same unchanged-set question.
		open, listErr := options.Client.OpenTaskQuestions(ctx)
		if listErr != nil {
			return err
		}
		for _, item := range open {
			if item.ProjectIdent == options.Project && item.TaskID == taskID && item.Question == question {
				return os.WriteFile(marker, []byte(encoded+"\n"), 0600)
			}
		}
		return err
	}
	return os.WriteFile(marker, []byte(encoded+"\n"), 0600)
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

// errNotRecoverable marks a completed check that keeps a worktree, as opposed
// to a Git or gateway operation that failed before the check could finish.
var errNotRecoverable = errors.New("commits are not recoverable from the remote")

func notRecoverable(reason string) error { return fmt.Errorf("%w: %s", errNotRecoverable, reason) }

func (w *Worktrees) recoverable(ctx context.Context, path string, task storage.Task, options CleanupOptions) error {
	if err := noGitOperation(ctx, path); err != nil {
		return err
	}
	branch, err := cleanupGit(ctx, path, "branch", "--show-current")
	if err != nil {
		return err
	}
	if branch == "" {
		return notRecoverable("task branch has no upstream")
	}
	// git config --get exits 1 for a missing key; anything else is a failed read.
	remote, err := cleanupGit(ctx, path, "config", "--get", "branch."+branch+".remote")
	if err != nil && !gitExited(err, 1) {
		return err
	}
	if remote == "" || remote == "." {
		return notRecoverable("task branch has no remote upstream")
	}
	mergeRef, err := cleanupGit(ctx, path, "config", "--get", "branch."+branch+".merge")
	if err != nil && !gitExited(err, 1) {
		return err
	}
	if !strings.HasPrefix(mergeRef, "refs/heads/") {
		return notRecoverable("task branch has no remote merge ref")
	}
	remoteTip, err := cleanupGit(ctx, path, "ls-remote", "--refs", remote, mergeRef)
	if err != nil {
		return err
	}
	sha, ref, ok := strings.Cut(remoteTip, "\t")
	if !ok || ref != mergeRef || !validCommit(sha) {
		return w.recoverableAfterMerge(ctx, path, branch, task, options)
	}
	tracking := "refs/remotes/" + remote + "/" + strings.TrimPrefix(mergeRef, "refs/heads/")
	if _, err := cleanupGit(ctx, path, "fetch", "--no-tags", remote, "+"+mergeRef+":"+tracking); err != nil {
		return err
	}
	// The fetch just wrote the tracking ref, so failing to read it is a failed operation.
	trackingTip, err := cleanupGit(ctx, path, "rev-parse", "--verify", tracking)
	if err != nil {
		return err
	}
	if trackingTip != sha {
		return notRecoverable("remote task branch moved during fetch")
	}
	// Exit status 1 means not an ancestor; anything else is a failed check.
	if _, err := cleanupGit(ctx, path, "merge-base", "--is-ancestor", "HEAD", tracking); err != nil {
		if !gitExited(err, 1) {
			return err
		}
		return notRecoverable("task commits are not on the live remote branch")
	}
	return nil
}

// gitExited reports whether Git ran to completion with the documented status.
func gitExited(err error, status int) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit) && exit.ExitCode() == status
}

func noGitOperation(ctx context.Context, path string) error {
	for _, operation := range []string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "rebase-apply", "rebase-merge", "sequencer"} {
		gitPath, err := cleanupGit(ctx, path, "rev-parse", "--path-format=absolute", "--git-path", operation)
		if err != nil {
			return err
		}
		if _, err := os.Lstat(gitPath); !os.IsNotExist(err) {
			return notRecoverable("Git operation " + operation + " is in progress")
		}
	}
	return nil
}

func (w *Worktrees) recoverableAfterMerge(ctx context.Context, path, branch string, task storage.Task, options CleanupOptions) error {
	if !eligibleForBranchRetirement(task) || task.Submission.Branch != branch {
		return notRecoverable("task branch is not present on its remote")
	}
	head, err := cleanupGit(ctx, path, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return err
	}
	if head != task.Submission.Commit {
		return notRecoverable("worktree head is not the verified submitted commit")
	}
	binding, err := options.Client.TaskCheckoutBinding(ctx, options.Project, task.ID)
	if err != nil {
		return fmt.Errorf("load checkout binding: %w", err)
	}
	if binding == nil || binding.LargeRepository {
		return notRecoverable("task checkout binding is unavailable")
	}
	checkout := New(path)
	if err := checkout.ValidatePushRepository(ctx, binding.Repository); err != nil {
		return fmt.Errorf("%w: %w", errNotRecoverable, err)
	}
	if err := checkout.verifiedMergedTarget(ctx, task, binding); err != nil {
		return err
	}
	return nil
}

func cleanupGit(ctx context.Context, directory string, args ...string) (string, error) {
	gitArgs := append([]string{"-C", directory, "-c", "core.fsmonitor=false"}, args...)
	cmd := exec.CommandContext(ctx, "git", gitArgs...)
	// Children such as ssh may hold the output pipes after git is killed.
	cmd.WaitDelay = time.Second
	output, err := cmd.CombinedOutput()
	if err != nil {
		if ctx.Err() != nil {
			return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), ctx.Err())
		}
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
