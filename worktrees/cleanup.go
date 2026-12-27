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

	"github.com/google/uuid"
	"github.com/nitecon/amux/desktop/hidewindow"
	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/identity/agent"
	"github.com/rs/zerolog/log"
)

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
	managed := 0
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		path, pathErr := TaskWorktreePath(options.Root, options.Project, entry.Name())
		if pathErr == nil && New(path).IsManagedWorktree(ctx) {
			managed++
		}
	}
	if options.ManagedCount > 0 {
		managed = options.ManagedCount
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
		path, pathErr := TaskWorktreePath(options.Root, options.Project, entry.Name())
		if pathErr != nil || !New(path).IsManagedWorktree(ctx) {
			continue
		}
		removed, note, removeErr := w.removeCandidate(ctx, options, entry.Name(), path)
		if removeErr != nil {
			errs = append(errs, removeErr)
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

func (w *Worktrees) retireCompletedBranches(ctx context.Context, options CleanupOptions) error {
	refs, err := cleanupGit(ctx, w.directory, "ls-remote", "--heads", "origin")
	if err != nil {
		return err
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
	pending, err := options.Client.PendingTaskBranchRetirements(ctx, options.Project)
	if err != nil {
		return err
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
		task, err := options.Client.Task(ctx, options.Project, id)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if task == nil || !eligibleForBranchRetirement(*task) {
			continue
		}
		binding, err := options.Client.TaskCheckoutBinding(ctx, options.Project, id)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if binding == nil || binding.Branch != remoteBranch {
			continue
		}
		closedTree, err := w.closedTree(ctx, options, task.ID)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !closedTree {
			continue
		}
		// Recheck the durable completion record immediately before remote retirement.
		task, err = options.Client.Task(ctx, options.Project, id)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if task == nil {
			continue
		}
		closedTree, err = w.closedTree(ctx, options, task.ID)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !closedTree || !eligibleForBranchRetirement(*task) {
			continue
		}
		if err := w.retireBranch(ctx, options, *task); err != nil {
			errs = append(errs, fmt.Errorf("retire task branch %s: %w", id, err))
		}
	}
	return errors.Join(errs...)
}

func pressureReached(worktrees, slots int) bool { return slots > 0 && worktrees >= 2*slots }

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
			continue
		}
		tracking := "refs/remotes/origin/" + branch
		if _, err := cleanupGit(ctx, w.directory, "fetch", "--no-tags", "origin", "+"+ref+":"+tracking); err != nil {
			continue
		}
		if _, err := cleanupGit(ctx, w.directory, "merge-base", "--is-ancestor", task.MergedCommit, tracking); err == nil {
			return nil
		}
	}
	return fmt.Errorf("recorded integration commit is not reachable from the live target or default branch")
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
		if w.unpublishedReview(ctx, path, task, options) == nil {
			return nil
		}
		return w.recoverableAfterMerge(ctx, path, branch, task, options)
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
		return fmt.Errorf("task commits are not recoverable from the live remote")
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

// unpublishedReview accepts a review checkout that never left its required
// commit, which ensureTaskCheckout leaves unpublished while it is on origin.
func (w *Worktrees) unpublishedReview(ctx context.Context, path string, task storage.Task, options CleanupOptions) error {
	if options.Client == nil {
		return fmt.Errorf("task checkout binding is unavailable")
	}
	binding, err := options.Client.TaskCheckoutBinding(ctx, options.Project, task.ID)
	if err != nil || binding == nil || binding.LargeRepository || binding.RequiredCommit == "" {
		return fmt.Errorf("task checkout binding has no required commit")
	}
	head, err := cleanupGit(ctx, path, "rev-parse", "--verify", "HEAD")
	// An integration evaluation starts at the base branch tip, which may be
	// ahead of the required commit; the origin check below still covers it.
	if err != nil || head != binding.RequiredCommit && !task.IntegrationEvaluation {
		return fmt.Errorf("worktree head is not the required commit")
	}
	if err := w.at(path).ValidatePushRepository(ctx, binding.Repository); err != nil {
		return err
	}
	for _, branch := range []string{binding.BaseBranch, binding.IntegrationTarget} {
		if branch == "" {
			continue
		}
		if found, err := w.commitOnRemoteBranch(ctx, path, branch, head); err == nil && found {
			return nil
		}
	}
	return fmt.Errorf("required commit %s is not on origin", head)
}

func (w *Worktrees) recoverableAfterMerge(ctx context.Context, path, branch string, task storage.Task, options CleanupOptions) error {
	if !eligibleForBranchRetirement(task) || task.Submission.Branch != branch {
		return fmt.Errorf("task branch is not present on its remote")
	}
	head, err := cleanupGit(ctx, path, "rev-parse", "--verify", "HEAD")
	if err != nil || head != task.Submission.Commit {
		return fmt.Errorf("worktree head is not the verified submitted commit")
	}
	binding, err := options.Client.TaskCheckoutBinding(ctx, options.Project, task.ID)
	if err != nil || binding == nil || binding.LargeRepository {
		return fmt.Errorf("task checkout binding is unavailable")
	}
	checkout := New(path)
	if err := checkout.ValidatePushRepository(ctx, binding.Repository); err != nil {
		return err
	}
	return checkout.verifiedMergedTarget(ctx, task, binding)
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
