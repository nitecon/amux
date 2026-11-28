// Package worktreecleanup removes completed, remotely recoverable task worktrees.
package worktreecleanup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/google/uuid"
	"github.com/nitecon/amux/gatewayclient"
	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
	"github.com/rs/zerolog/log"
)

type Runner struct {
	Client                  *gatewayclient.Client
	Root, Project, Checkout string
	Slots                   int
	ManagedCount            int
	Run                     storage.WorkerRun
	RetireBranches          bool
}

// Reconcile removes completed worktrees whose clean HEAD is reachable from
// their configured upstream. In-use, dirty, or unpushed checkouts are retained.
func (r Runner) Reconcile(ctx context.Context) error {
	if r.Client == nil || r.Root == "" || r.Project == "" || r.Checkout == "" {
		return fmt.Errorf("worktree cleanup requires client, root, project and checkout")
	}
	projectRoot := filepath.Join(r.Root, r.Project)
	var errs []error
	if r.RetireBranches {
		if err := r.retireCompletedBranches(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	entries, err := os.ReadDir(projectRoot)
	if os.IsNotExist(err) {
		return errorsJoin(errs)
	}
	if err != nil {
		return err
	}
	managed := 0
	for _, entry := range entries {
		if entry.IsDir() && projectid.IsManagedWorktree(ctx, filepath.Join(projectRoot, entry.Name())) {
			managed++
		}
	}
	if r.ManagedCount > 0 {
		managed = r.ManagedCount
	}
	pressure := pressureReached(managed, r.Slots)
	currentTask := r.Run.LocalTaskID
	if currentTask == "" && r.Run.Project == r.Project && r.Run.ConversationID != "" {
		if conversation, lookupErr := r.Client.Conversation(ctx, r.Run.Project, r.Run.ConversationID); lookupErr == nil {
			currentTask = conversation.TaskID
		}
	}
	var retained []string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		path := filepath.Join(projectRoot, entry.Name())
		if !projectid.IsManagedWorktree(ctx, path) {
			continue
		}
		if entry.Name() == currentTask {
			continue
		}
		removed, note, err := r.removeCandidate(ctx, entry.Name(), path, pressure)
		if err != nil {
			errs = append(errs, err)
		}
		if !removed && note != "" {
			retained = append(retained, note)
			log.Warn().Ctx(ctx).Str("project", r.Project).Str("task_id", entry.Name()).Str("path", path).Msg(note)
		}
	}
	if pressure && len(retained) > 0 {
		if err := r.askCleanupQuestion(ctx, projectRoot, retained); err != nil {
			errs = append(errs, err)
		}
	}
	return errorsJoin(errs)
}

func (r Runner) retireCompletedBranches(ctx context.Context) error {
	refs, err := git(ctx, r.Checkout, "ls-remote", "--heads", "origin")
	if err != nil {
		return err
	}
	branches := map[string]string{}
	for _, line := range strings.Split(refs, "\n") {
		_, ref, ok := strings.Cut(line, "\t")
		branch, isBranch := strings.CutPrefix(ref, "refs/heads/")
		if !ok || !isBranch {
			continue
		}
		if len(branch) < 36 {
			continue
		}
		taskSuffix := branch[len(branch)-36:]
		id, parseErr := uuid.Parse(taskSuffix)
		if parseErr == nil && id.String() == taskSuffix {
			branches[id.String()] = branch
		}
	}
	lease, err := projectid.LockCheckout(r.Checkout)
	if err != nil {
		return nil
	}
	defer lease.Close()
	mutation, err := projectid.LockCheckoutMutation(r.Checkout)
	if err != nil {
		return nil
	}
	defer mutation.Close()
	var errs []error
	for id, remoteBranch := range branches {
		task, err := r.Client.Task(ctx, r.Project, id)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !eligibleForBranchRetirement(*task) {
			continue
		}
		binding, err := r.Client.TaskCheckoutBinding(ctx, r.Project, id)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if binding == nil || binding.Branch != remoteBranch {
			continue
		}
		closedTree, err := r.closedTree(ctx, task.ID)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !closedTree {
			continue
		}
		// Recheck the durable completion record immediately before remote retirement.
		task, err = r.Client.Task(ctx, r.Project, id)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		closedTree, err = r.closedTree(ctx, task.ID)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !closedTree || !eligibleForBranchRetirement(*task) {
			continue
		}
		if err := r.retireBranch(ctx, *task, r.Checkout); err != nil {
			errs = append(errs, fmt.Errorf("retire task branch %s: %w", id, err))
		}
	}
	return errorsJoin(errs)
}

func pressureReached(worktrees, slots int) bool { return slots > 0 && worktrees >= 2*slots }

func (r Runner) removeCandidate(ctx context.Context, taskID, path string, pressure bool) (bool, string, error) {
	task, err := r.Client.Task(ctx, r.Project, taskID)
	if err != nil {
		return false, "", err
	}
	completed := closed(task.Status)
	if completed {
		completed, err = r.closedTree(ctx, taskID)
		if err != nil {
			return false, "", err
		}
	}
	if !completed && !pressure {
		return false, "", nil
	}
	// The checkout lease protects active providers; the mutation lock serializes
	// cleanup with provisioning and submissions.
	lease, err := projectid.LockCheckout(path)
	if err != nil {
		return false, candidateNote(*task, path, "worktree is in use"), nil
	}
	defer lease.Close()
	mutation, err := projectid.LockCheckoutMutation(path)
	if err != nil {
		return false, candidateNote(*task, path, "Git operation is in progress"), nil
	}
	defer mutation.Close()
	if !projectid.IsManagedWorktree(ctx, path) {
		return false, "", nil
	}
	mainGit, err := git(ctx, r.Checkout, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return false, "", err
	}
	worktreeGit, err := git(ctx, path, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil || filepath.Clean(mainGit) != filepath.Clean(worktreeGit) {
		return false, "", nil
	}
	// Re-read completion and children after taking both local locks.
	task, err = r.Client.Task(ctx, r.Project, taskID)
	if err != nil {
		return false, "", err
	}
	completed = closed(task.Status)
	if completed {
		completed, err = r.closedTree(ctx, taskID)
		if err != nil {
			return false, "", err
		}
	}
	if !completed && !pressure {
		return false, "", nil
	}
	if !projectid.IsManagedWorktree(ctx, path) {
		return false, "", nil
	}
	status, err := projectid.ReadWorktreeStatus(ctx, path)
	if err != nil || status.Changes != "" {
		if err != nil {
			return false, "", err
		}
		return false, candidateNote(*task, path, "unpublished working-tree changes: "+status.Changes), nil
	}
	ignored, err := git(ctx, path, "ls-files", "--others", "--ignored", "--exclude-standard", "--directory")
	if err != nil {
		return false, "", err
	}
	if ignored != "" {
		return false, candidateNote(*task, path, "ignored user files: "+ignored), nil
	}
	if err := r.recoverable(ctx, path, *task); err != nil {
		return false, candidateNote(*task, path, "commits are not recoverable from the remote"), nil
	}
	if _, err := git(ctx, r.Checkout, "worktree", "remove", "--", path); err != nil {
		return false, "", err
	}
	return true, "", nil
}

func (r Runner) retireBranch(ctx context.Context, task storage.Task, directory string) error {
	if !eligibleForBranchRetirement(task) {
		return nil
	}
	binding, err := r.Client.TaskCheckoutBinding(ctx, r.Project, task.ID)
	if err != nil {
		return err
	}
	if binding == nil || binding.LargeRepository || binding.Branch == binding.DefaultBranch || binding.Branch != task.Submission.Branch {
		return nil
	}
	if err := projectid.ValidatePushRepository(ctx, directory, binding.Repository); err != nil {
		return err
	}
	if err := verifiedMergedTarget(ctx, directory, task, binding); err != nil {
		return err
	}
	return projectid.DeleteTaskRemoteBranch(ctx, directory, binding.Branch, task.Submission.Commit)
}

func eligibleForBranchRetirement(task storage.Task) bool {
	return task.Status == "done" && task.MergedCommit != "" && task.Submission != nil && !task.Submission.Large
}

func verifiedMergedTarget(ctx context.Context, directory string, task storage.Task, binding *storage.TaskCheckoutBinding) error {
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
		if _, err := git(ctx, directory, "ls-remote", "--exit-code", "--refs", "origin", ref); err != nil {
			continue
		}
		tracking := "refs/remotes/origin/" + branch
		if _, err := git(ctx, directory, "fetch", "--no-tags", "origin", "+"+ref+":"+tracking); err != nil {
			continue
		}
		if _, err := git(ctx, directory, "merge-base", "--is-ancestor", task.MergedCommit, tracking); err == nil {
			return nil
		}
	}
	return fmt.Errorf("recorded integration commit is not reachable from the live target or default branch")
}

func candidateNote(task storage.Task, path, reason string) string {
	return fmt.Sprintf("%s (%s), %s: %s", task.Title, task.ID, path, reason)
}

func (r Runner) askCleanupQuestion(ctx context.Context, projectRoot string, candidates []string) error {
	if r.Run.Owner.SessionID == "" {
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
	taskID := r.Run.LocalTaskID
	if taskID == "" {
		conversation, err := r.Client.Conversation(ctx, r.Project, r.Run.ConversationID)
		if err != nil {
			return err
		}
		taskID = conversation.TaskID
	}
	if taskID == "" {
		return nil
	}
	open, err := r.Client.OpenTaskQuestions(ctx)
	if err != nil {
		return err
	}
	for _, item := range open {
		if item.ProjectIdent == r.Project && item.TaskID == taskID && item.Question == question {
			return os.WriteFile(marker, []byte(encoded+"\n"), 0600)
		}
	}
	if _, err := r.Client.AskTaskQuestion(ctx, r.Project, taskID, question,
		[]string{"Keep these worktrees", "Publish or reconcile the work", "Review each candidate"}, &r.Run.Owner); err != nil {
		// A concurrent run may have created the same unchanged-set question.
		open, listErr := r.Client.OpenTaskQuestions(ctx)
		if listErr != nil {
			return err
		}
		for _, item := range open {
			if item.ProjectIdent == r.Project && item.TaskID == taskID && item.Question == question {
				return os.WriteFile(marker, []byte(encoded+"\n"), 0600)
			}
		}
		return err
	}
	return os.WriteFile(marker, []byte(encoded+"\n"), 0600)
}

func (r Runner) closedTree(ctx context.Context, taskID string) (bool, error) {
	children, err := r.Client.TaskSubtasks(ctx, r.Project, taskID)
	if err != nil {
		return false, err
	}
	for _, child := range children {
		if !closed(child.Status) {
			return false, nil
		}
		closedChildren, err := r.closedTree(ctx, child.ID)
		if err != nil || !closedChildren {
			return closedChildren, err
		}
	}
	return true, nil
}

func closed(status string) bool { return status == "done" || status == "cancelled" }

func (r Runner) recoverable(ctx context.Context, path string, task storage.Task) error {
	if err := noGitOperation(ctx, path); err != nil {
		return err
	}
	branch, err := git(ctx, path, "branch", "--show-current")
	if err != nil || branch == "" {
		return fmt.Errorf("task branch has no upstream")
	}
	remote, err := git(ctx, path, "config", "--get", "branch."+branch+".remote")
	if err != nil || remote == "" || remote == "." {
		return fmt.Errorf("task branch has no remote upstream")
	}
	mergeRef, err := git(ctx, path, "config", "--get", "branch."+branch+".merge")
	if err != nil || !strings.HasPrefix(mergeRef, "refs/heads/") {
		return fmt.Errorf("task branch has no remote merge ref")
	}
	remoteTip, err := git(ctx, path, "ls-remote", "--refs", remote, mergeRef)
	if err != nil {
		return err
	}
	sha, ref, ok := strings.Cut(remoteTip, "\t")
	if !ok || ref != mergeRef || len(sha) < 40 {
		return r.recoverableAfterMerge(ctx, path, branch, task)
	}
	tracking := "refs/remotes/" + remote + "/" + strings.TrimPrefix(mergeRef, "refs/heads/")
	if _, err := git(ctx, path, "fetch", "--no-tags", remote, "+"+mergeRef+":"+tracking); err != nil {
		return err
	}
	trackingTip, err := git(ctx, path, "rev-parse", "--verify", tracking)
	if err != nil || trackingTip != sha {
		return fmt.Errorf("remote task branch moved during fetch")
	}
	if _, err := git(ctx, path, "merge-base", "--is-ancestor", "HEAD", tracking); err != nil {
		return fmt.Errorf("task commits are not recoverable from the live remote")
	}
	return nil
}

func noGitOperation(ctx context.Context, path string) error {
	for _, operation := range []string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "rebase-apply", "rebase-merge", "sequencer"} {
		gitPath, err := git(ctx, path, "rev-parse", "--path-format=absolute", "--git-path", operation)
		if err != nil {
			return err
		}
		if _, err := os.Lstat(gitPath); !os.IsNotExist(err) {
			return fmt.Errorf("Git operation %s is in progress", operation)
		}
	}
	return nil
}

func (r Runner) recoverableAfterMerge(ctx context.Context, path, branch string, task storage.Task) error {
	if !eligibleForBranchRetirement(task) || task.Submission.Branch != branch {
		return fmt.Errorf("task branch is not present on its remote")
	}
	head, err := git(ctx, path, "rev-parse", "--verify", "HEAD")
	if err != nil || head != task.Submission.Commit {
		return fmt.Errorf("worktree head is not the verified submitted commit")
	}
	binding, err := r.Client.TaskCheckoutBinding(ctx, r.Project, task.ID)
	if err != nil || binding == nil || binding.LargeRepository {
		return fmt.Errorf("task checkout binding is unavailable")
	}
	if err := projectid.ValidatePushRepository(ctx, path, binding.Repository); err != nil {
		return err
	}
	return verifiedMergedTarget(ctx, path, task, binding)
}

func git(ctx context.Context, dir string, args ...string) (string, error) {
	all := append([]string{"-C", dir, "-c", "core.fsmonitor=false"}, args...)
	output, err := exec.CommandContext(ctx, "git", all...).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(output)))
	}
	return strings.TrimSpace(string(output)), nil
}

func errorsJoin(errs []error) error {
	if len(errs) == 0 {
		return nil
	}
	return fmt.Errorf("worktree reconciliation: %v", errs)
}
