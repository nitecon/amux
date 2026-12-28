package worktrees

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
	"github.com/nitecon/amux/desktop/hidewindow"
	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
	"github.com/rs/zerolog/log"
)

// CleanupClient is the gateway surface needed to reconcile managed worktrees.
type CleanupClient interface {
	Task(context.Context, string, string) (*storage.Task, error)
}

// CleanupOptions contains host and gateway state used only during cleanup.
type CleanupOptions struct {
	Client  CleanupClient
	Root    string
	Project string
	// Branches also deletes the origin branches of finished tasks whose
	// worktrees are already gone. It reads every branch on origin.
	Branches bool
}

// Cleanup retires every managed worktree of the project that no agent is
// using. Unfinished work is committed and pushed to the task branch before the
// worktree is removed, so the next agent continues from origin. A task whose
// work is on the default branch also loses its task branch, here and on origin.
// A worktree that cannot be saved is kept and retried on the next pass.
func (w *Worktrees) Cleanup(ctx context.Context, options CleanupOptions) error {
	if w == nil || options.Client == nil || options.Root == "" || options.Project == "" || w.directory == "" {
		return fmt.Errorf("worktree cleanup requires client, root, project and checkout")
	}
	projectRoot := filepath.Join(options.Root, options.Project)
	entries, err := os.ReadDir(projectRoot)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	var errs []error
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		path, pathErr := TaskWorktreePath(options.Root, options.Project, entry.Name())
		if pathErr != nil || !New(path).IsManagedWorktree(ctx) {
			continue
		}
		if err := w.retireCandidate(ctx, options, entry.Name(), path); err != nil {
			log.Warn().Ctx(ctx).Err(err).Str("project", options.Project).Str("task_id", entry.Name()).Str("path", path).Msg("kept task worktree")
			errs = append(errs, err)
		}
	}
	if options.Branches {
		if err := w.retireMergedBranches(ctx, options); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (w *Worktrees) retireCandidate(ctx context.Context, options CleanupOptions, taskID, path string) error {
	// The checkout lease protects a running agent; the mutation lock serializes
	// cleanup with provisioning.
	checkout := New(path)
	lease, err := checkout.LockCheckout()
	if err != nil {
		return nil
	}
	defer lease.Close()
	mutation, err := checkout.LockCheckoutMutation()
	if err != nil {
		return nil
	}
	defer mutation.Close()
	if !checkout.IsManagedWorktree(ctx) {
		return nil
	}
	mainGit, err := cleanupCommonGitDirectory(ctx, w.directory)
	if err != nil {
		return err
	}
	worktreeGit, err := cleanupCommonGitDirectory(ctx, path)
	if err != nil || filepath.Clean(mainGit) != filepath.Clean(worktreeGit) {
		return nil
	}
	task, err := options.Client.Task(ctx, options.Project, taskID)
	if err != nil || task == nil {
		return err
	}
	return w.retire(ctx, path, taskID, task.Status == "done")
}

// retire saves and removes one worktree. The caller holds its locks.
func (w *Worktrees) retire(ctx context.Context, path, taskID string, done bool) error {
	if err := abortGitOperations(ctx, path); err != nil {
		return err
	}
	branch, _ := cleanupGit(ctx, path, "branch", "--show-current")
	head, err := cleanupGit(ctx, path, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return err
	}
	// Only a finished task with nothing left in its worktree gives up its branch.
	status, err := cleanupGit(ctx, path, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return err
	}
	merged := done && status == "" && w.onDefaultBranch(ctx, head)
	if !merged {
		if err := w.saveToOrigin(ctx, path, branch, head); err != nil {
			return err
		}
	}
	if _, err := cleanupGit(ctx, w.directory, "worktree", "remove", "--force", "--", path); err != nil {
		return err
	}
	if branch == "" {
		return nil
	}
	_, _ = cleanupGit(ctx, w.directory, "branch", "-D", "--", branch)
	if merged && strings.HasSuffix(branch, taskID) {
		if _, err := cleanupGit(ctx, w.directory, "push", "origin", "--delete", "refs/heads/"+branch); err != nil {
			log.Debug().Err(err).Str("branch", branch).Msg("task branch was not on origin")
		}
	}
	return nil
}

// saveToOrigin commits pending changes and pushes the task branch unless origin
// already has the commit.
func (w *Worktrees) saveToOrigin(ctx context.Context, path, branch, head string) error {
	status, err := cleanupGit(ctx, path, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return err
	}
	if status == "" {
		if branch != "" {
			// Origin has this commit when its task branch is at or ahead of it.
			if tip, _ := w.remoteBranchTip(ctx, w.directory, branch); tip != "" {
				if _, err := cleanupGit(ctx, w.directory, "merge-base", "--is-ancestor", head, tip); err == nil {
					return nil
				}
			}
		}
		// A commit another origin branch holds, such as the default branch, is safe.
		holders, err := cleanupGit(ctx, path, "branch", "--remotes", "--contains", head, "--format=%(refname:short)")
		if err == nil {
			for _, holder := range strings.Fields(holders) {
				if holder != "origin/"+branch && strings.HasPrefix(holder, "origin/") {
					if tip, _ := w.remoteBranchTip(ctx, w.directory, strings.TrimPrefix(holder, "origin/")); tip != "" {
						if _, err := cleanupGit(ctx, w.directory, "merge-base", "--is-ancestor", head, tip); err == nil {
							return nil
						}
					}
				}
			}
		}
	}
	if branch == "" {
		return fmt.Errorf("worktree has unsaved work and no branch to push it to")
	}
	if status != "" {
		if _, err := cleanupGit(ctx, path, "add", "-A"); err != nil {
			return err
		}
		if _, err := cleanupGit(ctx, path, "commit", "--no-verify", "-m", "Stop hook on "+head); err != nil {
			return err
		}
	}
	if _, err = cleanupGit(ctx, path, "push", "origin", "HEAD:refs/heads/"+branch); err == nil {
		return nil
	}
	// Origin's task branch went another way. Keep both: this work goes to a
	// branch of its own beside it.
	head, headErr := cleanupGit(ctx, path, "rev-parse", "--verify", "HEAD")
	if headErr != nil {
		return err
	}
	_, err = cleanupGit(ctx, path, "push", "origin", "HEAD:refs/heads/"+branch+"-"+head[:12])
	return err
}

// defaultTip fetches and returns the tip of origin's default branch.
func (w *Worktrees) defaultTip(ctx context.Context) (string, error) {
	branch, err := w.RemoteDefaultBranch(ctx)
	if err != nil {
		return "", err
	}
	return w.remoteBranchTip(ctx, w.directory, branch)
}

// onDefaultBranch reports whether origin's default branch holds the commit.
func (w *Worktrees) onDefaultBranch(ctx context.Context, commit string) bool {
	tip, err := w.defaultTip(ctx)
	return err == nil && w.reaches(ctx, tip, commit)
}

// reaches reports whether tip holds the commit. Both must be known locally.
func (w *Worktrees) reaches(ctx context.Context, tip, commit string) bool {
	if tip == "" || commit == "" {
		return false
	}
	_, err := cleanupGit(ctx, w.directory, "merge-base", "--is-ancestor", commit, tip)
	return err == nil
}

// retireMergedBranches deletes the task branches of finished tasks whose work
// is on the default branch, wherever the branch was created. A local branch
// also goes when origin's branch of the same name already holds its commit.
func (w *Worktrees) retireMergedBranches(ctx context.Context, options CleanupOptions) error {
	defaultTip, err := w.defaultTip(ctx)
	if err != nil {
		return err
	}
	heads, err := cleanupGit(ctx, w.directory, "ls-remote", "--heads", "origin")
	if err != nil {
		return err
	}
	checkedOut, err := cleanupGit(ctx, w.directory, "worktree", "list", "--porcelain")
	if err != nil {
		return err
	}
	checkedOut += "\n"
	done := make(map[string]bool)
	finished := func(branch string) bool {
		taskID := branchTask(branch)
		if taskID == "" {
			return false
		}
		if known, ok := done[taskID]; ok {
			return known
		}
		task, err := options.Client.Task(ctx, options.Project, taskID)
		done[taskID] = err == nil && task != nil && task.Status == "done"
		return done[taskID]
	}
	origin := make(map[string]string)
	var merged []string
	for _, line := range strings.Split(heads, "\n") {
		commit, ref, ok := strings.Cut(line, "\t")
		branch, isBranch := strings.CutPrefix(ref, "refs/heads/")
		if !ok || !isBranch {
			continue
		}
		origin[branch] = commit
		if !strings.Contains(checkedOut, "branch "+ref+"\n") && w.reaches(ctx, defaultTip, commit) && finished(branch) {
			merged = append(merged, ref)
			delete(origin, branch)
		}
	}
	locals, err := cleanupGit(ctx, w.directory, "for-each-ref", "--format=%(objectname)\t%(refname)", "refs/heads")
	if err != nil {
		return err
	}
	for _, line := range strings.Split(locals, "\n") {
		commit, ref, ok := strings.Cut(line, "\t")
		branch, isBranch := strings.CutPrefix(ref, "refs/heads/")
		if !ok || !isBranch || strings.Contains(checkedOut, "branch "+ref+"\n") {
			continue
		}
		// Fetching origin's branch makes its commit known here before comparing.
		saved := false
		if tip := origin[branch]; tip != "" && branchTask(branch) != "" {
			if tip != commit {
				tip, _ = w.remoteBranchTip(ctx, w.directory, branch)
			}
			saved = w.reaches(ctx, tip, commit)
		}
		if saved || w.reaches(ctx, defaultTip, commit) && finished(branch) {
			_, _ = cleanupGit(ctx, w.directory, "branch", "-D", "--", branch)
		}
	}
	// Origin refuses a long list in one request less often in small groups.
	for len(merged) > 0 {
		group := merged[:min(50, len(merged))]
		merged = merged[len(group):]
		if _, pushErr := cleanupGit(ctx, w.directory, append([]string{"push", "origin", "--delete"}, group...)...); pushErr != nil {
			err = errors.Join(err, pushErr)
		}
	}
	return err
}

// branchTask returns the task a task branch is named after, or an empty string
// for any other branch.
func branchTask(branch string) string {
	if len(branch) < 36 {
		return ""
	}
	taskID := branch[len(branch)-36:]
	if id, err := uuid.Parse(taskID); err != nil || id.String() != taskID {
		return ""
	}
	return taskID
}

// abortGitOperations returns a worktree whose agent stopped in the middle of a
// merge, rebase, cherry-pick or revert to the commit it had before. The next
// agent repeats the operation; a half-resolved one cannot be saved to a branch.
func abortGitOperations(ctx context.Context, path string) error {
	operations := []struct{ marker, command string }{
		{"MERGE_HEAD", "merge"}, {"CHERRY_PICK_HEAD", "cherry-pick"}, {"REVERT_HEAD", "revert"},
		{"rebase-apply", "rebase"}, {"rebase-merge", "rebase"},
	}
	for _, operation := range operations {
		gitPath, err := cleanupGit(ctx, path, "rev-parse", "--path-format=absolute", "--git-path", operation.marker)
		if err != nil {
			return err
		}
		if _, err := os.Lstat(gitPath); os.IsNotExist(err) {
			continue
		}
		if _, err := cleanupGit(ctx, path, operation.command, "--abort"); err != nil {
			return err
		}
	}
	return nil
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
