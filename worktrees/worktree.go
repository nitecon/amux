package worktrees

import (
	"context"
	"strings"

	projectid "github.com/nitecon/amux/identity/project"
)

// WorktreeStatus is a bounded, read-only snapshot of a Git checkout.
type WorktreeStatus struct {
	Branch  string
	Changes string
	Commits []string
}

// ReadWorktreeStatus observes the current branch, short status, and the eight
// most recent commits using the same bounded, environment-scrubbed Git runner
// as checkout identity resolution.
func (w *Worktrees) ReadWorktreeStatus(ctx context.Context) (WorktreeStatus, error) {
	checkout, err := projectid.ResolveCheckout(ctx, w.directory)
	if err != nil {
		return WorktreeStatus{}, err
	}
	return w.readWorktreeStatus(ctx, checkout.Directory)
}

func (w *Worktrees) readWorktreeStatus(ctx context.Context, directory string) (WorktreeStatus, error) {
	branch, err := w.readGit(ctx, directory, "branch", "--show-current")
	if err != nil {
		return WorktreeStatus{}, err
	}
	changes, err := w.readGit(ctx, directory, "-c", "core.fsmonitor=false", "status", "--short")
	if err != nil {
		return WorktreeStatus{}, err
	}
	commits, err := w.readGit(ctx, directory, "log", "-8", "--format=%h  %s")
	if err != nil {
		if projectid.IsGitContextError(err) {
			return WorktreeStatus{}, err
		}
		// Git treats log on an unborn branch as an error; the branch and short
		// status remain useful, with no recent commits to display.
		if _, headErr := w.readGit(ctx, directory, "rev-parse", "--verify", "--quiet", "HEAD"); headErr == nil {
			return WorktreeStatus{}, err
		} else if projectid.IsGitContextError(headErr) {
			return WorktreeStatus{}, headErr
		}
		commits = ""
	}
	result := WorktreeStatus{Branch: strings.TrimRight(branch, "\r\n"), Changes: strings.TrimRight(changes, "\r\n")}
	for _, line := range strings.Split(strings.TrimRight(commits, "\r\n"), "\n") {
		if line != "" {
			result.Commits = append(result.Commits, strings.TrimSuffix(line, "\r"))
		}
	}
	return result, nil
}
