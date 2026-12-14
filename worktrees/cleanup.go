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
	"strings"

	"github.com/google/uuid"
	"github.com/nitecon/amux/identity/agent"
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
	PendingTaskBranchRetirements(context.Context, string) ([]storage.TaskBranchRetirement, error)
	BeginTaskBranchRetirement(context.Context, string, string, string, string) (*storage.TaskBranchRetirement, error)
	FinishTaskBranchRetirement(context.Context, string, string, string, string, bool) error
	AskTaskQuestion(context.Context, string, string, string, []string, *agent.Origin) (json.RawMessage, error)
	ResolveHousekeepingQuestion(context.Context, string, string, string) error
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
	if err := w.reconcilePendingResolutions(ctx, options); err != nil {
		errs = append(errs, err)
	}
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
	for _, entry := range entries {
		if !entry.IsDir() || entry.Name() == currentTask {
			continue
		}
		path, pathErr := TaskWorktreePath(options.Root, options.Project, entry.Name())
		if pathErr != nil || !New(path).IsManagedWorktree(ctx) {
			continue
		}
		removed, note, removeErr := w.removeCandidate(ctx, options, entry.Name(), path, pressure)
		if removeErr != nil {
			errs = append(errs, removeErr)
		}
		if !removed && note != "" {
			log.Warn().Ctx(ctx).Str("project", options.Project).Str("task_id", entry.Name()).Str("path", path).Msg(note)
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

func (w *Worktrees) removeCandidate(ctx context.Context, options CleanupOptions, taskID, path string, pressure bool) (bool, string, error) {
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
	// Ignored files such as build output are disposable and do not appear here.
	reason := ""
	if status.Changes != "" {
		reason = "uncommitted changes:\n" + status.Changes
	} else if reason, err = w.localOnlyWork(ctx, path, *task, options); err != nil {
		return false, "", err
	}
	if reason == "" {
		// Record the questions asked about this worktree outside its Git
		// directory before removal deletes the marker that lists them.
		// An unreadable marker keeps the worktree so its IDs are not lost.
		asked, err := askedCleanupQuestions(ctx, path)
		if err != nil {
			return false, "", err
		}
		pending, err := w.recordPendingResolution(ctx, options.Project, task.ID, path, asked)
		if err != nil {
			return false, "", err
		}
		if _, err := cleanupGit(ctx, w.directory, "worktree", "remove", "--", path); err != nil {
			return false, "", err
		}
		if pending == "" {
			return true, "", nil
		}
		return true, "", resolvePending(ctx, options, pending)
	}
	if pressure {
		err = askCleanupQuestion(ctx, options, *task, path, reason)
	}
	return false, candidateNote(*task, path, reason), err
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
	return fmt.Sprintf("%s (%s), %s: %s", task.Title, task.ID, path, strings.ReplaceAll(reason, "\n", "; "))
}

// askCleanupQuestion asks once, on the worktree's own closed task, about local
// work that only the user can decide on. A marker in the worktree's Git
// directory remembers the asked state on its first line, so the question
// repeats only after the head or the working-tree status changes. The
// following lines keep the IDs of the questions asked about this worktree so
// cleanup can resolve them once the worktree is removed.
func askCleanupQuestion(ctx context.Context, options CleanupOptions, task storage.Task, path, reason string) error {
	head, err := cleanupGit(ctx, path, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	marker, err := cleanupQuestionMarker(ctx, path)
	if err != nil {
		return err
	}
	fingerprint := sha256.Sum256([]byte(head + "\n" + reason))
	encoded := hex.EncodeToString(fingerprint[:])
	previous, asked, err := readCleanupMarker(marker)
	if err != nil {
		return err
	}
	if previous == encoded {
		return nil
	}
	if len(reason) > 2000 {
		reason = reason[:2000] + "\n(more omitted)"
	}
	host, _ := os.Hostname()
	question := fmt.Sprintf("Amux kept the worktree of this closed task on %s because it holds %s\nPath: %s\nPublish or discard that work and Amux removes the worktree on a later pass. Until the worktree changes, Amux keeps it and does not ask again.", host, reason, path)
	raw, err := options.Client.AskTaskQuestion(ctx, options.Project, task.ID, question,
		[]string{"Keep this worktree", "I will publish or discard the work"}, nil)
	if err != nil {
		return err
	}
	var acknowledged storage.TaskQuestion
	if json.Unmarshal(raw, &acknowledged) == nil && validQuestionID(acknowledged.ID) {
		asked = append(asked, acknowledged.ID)
	}
	return os.WriteFile(marker, []byte(strings.Join(append([]string{encoded}, asked...), "\n")+"\n"), 0600)
}

func cleanupQuestionMarker(ctx context.Context, path string) (string, error) {
	return cleanupGit(ctx, path, "rev-parse", "--path-format=absolute", "--git-path", "amux-cleanup-question")
}

// readCleanupMarker returns the asked-state fingerprint and the IDs of the
// questions asked about the worktree. Only a missing marker means nothing was
// asked; any other read failure is returned.
func readCleanupMarker(marker string) (string, []string, error) {
	content, err := os.ReadFile(marker)
	if os.IsNotExist(err) {
		return "", nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	lines := strings.Split(strings.TrimSpace(string(content)), "\n")
	var ids []string
	for _, line := range lines[1:] {
		if validQuestionID(line) {
			ids = append(ids, line)
		}
	}
	return lines[0], ids, nil
}

// askedCleanupQuestions lists the IDs of the cleanup questions asked about a
// worktree. Read it before removal, which deletes the worktree's Git directory.
func askedCleanupQuestions(ctx context.Context, path string) ([]string, error) {
	marker, err := cleanupQuestionMarker(ctx, path)
	if err != nil {
		return nil, err
	}
	_, ids, err := readCleanupMarker(marker)
	return ids, err
}

func validQuestionID(value string) bool {
	id, err := uuid.Parse(value)
	return err == nil && id != uuid.Nil && id.String() == value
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

// localOnlyWork describes work that exists only in the worktree, or returns ""
// when every commit is reachable from the live default branch or the live
// published task branch. Remote failures are errors so the next pass retries.
func (w *Worktrees) localOnlyWork(ctx context.Context, path string, task storage.Task, options CleanupOptions) (string, error) {
	if operation, err := gitOperation(ctx, path); err != nil || operation != "" {
		return operation, err
	}
	branch, err := cleanupGit(ctx, path, "branch", "--show-current")
	if err != nil {
		return "", err
	}
	taskRef := "refs/heads/" + branch
	listed, err := cleanupGit(ctx, path, "ls-remote", "--symref", "origin", "HEAD", taskRef)
	if err != nil {
		return "", err
	}
	// Only refs the remote lists now count; a stale tracking ref proves nothing.
	var refs []string
	for _, line := range strings.Split(listed, "\n") {
		if target, ok := strings.CutPrefix(line, "ref: "); ok {
			if ref, name, _ := strings.Cut(target, "\t"); name == "HEAD" && strings.HasPrefix(ref, "refs/heads/") {
				refs = append(refs, ref)
			}
		} else if _, ref, _ := strings.Cut(line, "\t"); branch != "" && ref == taskRef {
			refs = append(refs, ref)
		}
	}
	args := []string{"log", "--format=%h %s", "HEAD", "--not"}
	for _, ref := range refs {
		tracking := "refs/remotes/origin/" + strings.TrimPrefix(ref, "refs/heads/")
		if _, err := cleanupGit(ctx, path, "fetch", "--no-tags", "origin", "+"+ref+":"+tracking); err != nil {
			return "", err
		}
		args = append(args, tracking)
	}
	commits, err := cleanupGit(ctx, path, args...)
	if err != nil || commits == "" {
		return "", err
	}
	// A squash-merged submission is not an ancestor of the default branch.
	if w.recoverableAfterMerge(ctx, path, branch, task, options) == nil {
		return "", nil
	}
	return "commits that exist nowhere else:\n" + commits, nil
}

// gitOperation names an unfinished Git operation in the worktree, if any.
func gitOperation(ctx context.Context, path string) (string, error) {
	for _, operation := range []string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "rebase-apply", "rebase-merge", "sequencer"} {
		gitPath, err := cleanupGit(ctx, path, "rev-parse", "--path-format=absolute", "--git-path", operation)
		if err != nil {
			return "", err
		}
		if _, err := os.Lstat(gitPath); !os.IsNotExist(err) {
			return "an unfinished Git operation (" + operation + ")", nil
		}
	}
	return "", nil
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
	output, err := exec.CommandContext(ctx, "git", gitArgs...).CombinedOutput()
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

// Pending resolutions live in the shared Git directory, which outlives the
// removed worktree, until the gateway acknowledges them. Each file is named
// after its task and holds the project, the worktree path and the question IDs.
const pendingResolutionDirectory = "amux-cleanup-resolutions"

func (w *Worktrees) pendingResolutionDirectory(ctx context.Context) (string, error) {
	common, err := cleanupCommonGitDirectory(ctx, w.directory)
	if err != nil {
		return "", err
	}
	return filepath.Join(common, pendingResolutionDirectory), nil
}

// recordPendingResolution saves the question IDs to resolve once the worktree
// is gone. It returns the record's path, or empty when nothing was asked.
func (w *Worktrees) recordPendingResolution(ctx context.Context, project, taskID, path string, ids []string) (string, error) {
	if len(ids) == 0 {
		return "", nil
	}
	directory, err := w.pendingResolutionDirectory(ctx)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(directory, 0700); err != nil {
		return "", err
	}
	record := filepath.Join(directory, taskID)
	content := strings.Join(append([]string{project, taskID, path}, ids...), "\n") + "\n"
	return record, os.WriteFile(record, []byte(content), 0600)
}

// reconcilePendingResolutions retries recorded resolutions for this project
// whose worktree no longer exists, such as after a gateway failure or restart.
func (w *Worktrees) reconcilePendingResolutions(ctx context.Context, options CleanupOptions) error {
	directory, err := w.pendingResolutionDirectory(ctx)
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(directory)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, entry := range entries {
		if err := resolvePending(ctx, options, filepath.Join(directory, entry.Name())); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// resolvePending resolves a record's questions once its worktree is confirmed
// gone, then deletes the record. Resolution is idempotent, so a failure keeps
// the whole record for a later pass.
func resolvePending(ctx context.Context, options CleanupOptions, record string) error {
	content, err := os.ReadFile(record)
	if err != nil {
		return err
	}
	lines := strings.Split(strings.TrimSpace(string(content)), "\n")
	if len(lines) < 3 || lines[0] != options.Project {
		return nil
	}
	taskID, path := lines[1], lines[2]
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		return err // The worktree still exists; its next removal retries.
	}
	var errs []error
	for _, id := range lines[3:] {
		if !validQuestionID(id) {
			continue
		}
		if err := options.Client.ResolveHousekeepingQuestion(ctx, options.Project, taskID, id); err != nil {
			errs = append(errs, fmt.Errorf("resolve cleanup question %s: %w", id, err))
		}
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	return os.Remove(record)
}
