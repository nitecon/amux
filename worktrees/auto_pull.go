package worktrees

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/desktop/hidewindow"
	projectid "github.com/nitecon/amux/identity/project"
	"github.com/rs/zerolog/log"
)

const autoPullRepoTimeout = 2 * time.Minute

// PullResult describes the outcome of attempting to auto-pull a checkout.
type PullResult struct {
	Branch        string
	DefaultBranch string
	Pulled        bool
	SkippedReason string
}

type pullGitRunner func(ctx context.Context, directory string, args ...string) (string, error)

// AutoPullHost fast-forwards every configured or discovered checkout on this
// machine that is clean and on its default branch. It does nothing when
// auto_pull is disabled in client settings.
func AutoPullHost(ctx context.Context, extraDirectories ...string) error {
	settings := config.Get()
	if !settings.AutoPullEnabled() {
		return nil
	}
	directories := collectAutoPullDirectories(ctx, settings, extraDirectories)
	return autoPullHostDirectories(ctx, directories, autoPullRepoTimeout, func() bool {
		return config.Get().AutoPullEnabled()
	}, func(repoCtx context.Context, directory string) (PullResult, error) {
		return New(directory).autoPullWithGuard(repoCtx, func() bool {
			return config.Get().AutoPullEnabled()
		})
	})
}

func autoPullHostDirectories(
	ctx context.Context,
	directories []string,
	repoTimeout time.Duration,
	enabled func() bool,
	pullRepo func(context.Context, string) (PullResult, error),
) error {
	if repoTimeout <= 0 {
		repoTimeout = autoPullRepoTimeout
	}
	var errs []error
	for _, directory := range directories {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if enabled != nil && !enabled() {
			return nil
		}
		repoCtx, cancel := context.WithTimeout(ctx, repoTimeout)
		result, err := pullRepo(repoCtx, directory)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			log.Warn().Ctx(ctx).Err(err).Str("directory", directory).Msg("auto-pull repository")
			errs = append(errs, fmt.Errorf("%s: %w", directory, err))
			continue
		}
		if result.Pulled {
			log.Info().Ctx(ctx).Str("directory", directory).Str("branch", result.Branch).Msg("auto-pulled repository")
		}
	}
	return errors.Join(errs...)
}

func collectAutoPullDirectories(ctx context.Context, settings config.Client, extraDirectories []string) []string {
	seen := make(map[string]bool)
	var directories []string
	add := func(path string) {
		path = strings.TrimSpace(path)
		if path == "" {
			return
		}
		canonical, err := projectid.CanonicalDirectory(path)
		if err != nil || seen[canonical] {
			return
		}
		seen[canonical] = true
		directories = append(directories, canonical)
	}
	for _, path := range extraDirectories {
		add(path)
	}
	for _, path := range settings.Projects {
		add(path)
	}
	for _, checkout := range projectid.DiscoverLocalCheckouts(ctx, settings.ProjectsDirectory) {
		add(checkout.Directory)
	}
	sort.Strings(directories)
	return directories
}

// AutoPull fast-forwards the checkout to origin's default branch when the
// checkout is currently on that branch and has a clean working tree.
// Checkouts that are busy, detached, on another branch, dirty, without an
// origin remote, or diverged from origin are left untouched without error.
func (w *Worktrees) AutoPull(ctx context.Context) (PullResult, error) {
	return w.autoPullWithGuard(ctx, nil)
}

func (w *Worktrees) autoPullWithGuard(ctx context.Context, allowMerge func() bool) (PullResult, error) {
	if w == nil || strings.TrimSpace(w.directory) == "" {
		return PullResult{}, fmt.Errorf("auto-pull requires a checkout directory")
	}
	checkout, err := projectid.ResolveCheckout(ctx, w.directory)
	if err != nil {
		return PullResult{}, err
	}
	resolved := w.at(checkout.Directory)
	if resolved.IsManagedWorktree(ctx) {
		return PullResult{SkippedReason: "managed worktree"}, nil
	}
	lease, err := resolved.LockCheckout()
	if err != nil {
		if errors.Is(err, ErrCheckoutInUse) {
			return PullResult{SkippedReason: "checkout in use"}, nil
		}
		return PullResult{}, err
	}
	defer lease.Close()
	mutation, err := resolved.LockCheckoutMutation()
	if err != nil {
		if errors.Is(err, ErrCheckoutInUse) {
			return PullResult{SkippedReason: "checkout in use"}, nil
		}
		return PullResult{}, err
	}
	defer mutation.Close()
	return autoPullCheckout(ctx, checkout.Directory, pullGit, allowMerge)
}

func autoPullCheckout(ctx context.Context, directory string, runGit pullGitRunner, allowMerge func() bool) (PullResult, error) {
	linkedWorktree, inProgress, err := inspectCheckoutGitDir(ctx, directory, runGit)
	if err != nil {
		return PullResult{}, err
	}
	if linkedWorktree {
		return PullResult{SkippedReason: "linked worktree"}, nil
	}
	branch, err := runGit(ctx, directory, "branch", "--show-current")
	if err != nil {
		return PullResult{}, err
	}
	currentBranch := strings.TrimSpace(branch)
	if currentBranch == "" {
		return PullResult{SkippedReason: "detached HEAD"}, nil
	}
	if inProgress {
		return PullResult{Branch: currentBranch, SkippedReason: "git operation in progress"}, nil
	}
	status, err := runGit(ctx, directory, "status", "--porcelain", "--untracked-files=normal")
	if err != nil {
		return PullResult{Branch: currentBranch}, err
	}
	if strings.TrimSpace(status) != "" {
		return PullResult{Branch: currentBranch, SkippedReason: "dirty working tree"}, nil
	}
	originURL, err := runGit(ctx, directory, "remote", "get-url", "origin")
	if err != nil {
		if ctx.Err() != nil || projectid.IsGitContextError(err) {
			return PullResult{Branch: currentBranch}, err
		}
		return PullResult{Branch: currentBranch, SkippedReason: "no origin remote"}, nil
	}
	if strings.TrimSpace(originURL) == "" {
		return PullResult{Branch: currentBranch, SkippedReason: "no origin remote"}, nil
	}
	lsRemote, err := runGit(ctx, directory, "ls-remote", "--symref", "origin", "HEAD")
	if err != nil {
		return PullResult{Branch: currentBranch}, fmt.Errorf("read origin default branch: %w", err)
	}
	defaultBranch := parseRemoteDefaultBranch(lsRemote)
	if defaultBranch == "" {
		symref, symErr := runGit(ctx, directory, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD")
		if symErr != nil {
			if ctx.Err() != nil || projectid.IsGitContextError(symErr) {
				return PullResult{Branch: currentBranch}, symErr
			}
			return PullResult{Branch: currentBranch, SkippedReason: "default branch unknown"}, nil
		}
		defaultBranch = strings.TrimPrefix(strings.TrimSpace(symref), "origin/")
		if defaultBranch == "" {
			return PullResult{Branch: currentBranch, SkippedReason: "default branch unknown"}, nil
		}
	}
	if currentBranch != defaultBranch {
		return PullResult{Branch: currentBranch, DefaultBranch: defaultBranch, SkippedReason: "not on default branch"}, nil
	}
	head, err := runGit(ctx, directory, "rev-parse", "--verify", "--quiet", "HEAD")
	if err != nil {
		if ctx.Err() != nil || projectid.IsGitContextError(err) {
			return PullResult{Branch: currentBranch, DefaultBranch: defaultBranch}, err
		}
		return PullResult{Branch: currentBranch, DefaultBranch: defaultBranch, SkippedReason: "unborn branch"}, nil
	}
	head = strings.TrimSpace(head)
	tracking := "refs/remotes/origin/" + defaultBranch
	if _, err := runGit(ctx, directory, "fetch", "origin", "+refs/heads/"+defaultBranch+":"+tracking); err != nil {
		return PullResult{Branch: currentBranch, DefaultBranch: defaultBranch}, fmt.Errorf("fetch origin/%s: %w", defaultBranch, err)
	}
	remoteTip, err := runGit(ctx, directory, "rev-parse", "--verify", tracking)
	if err != nil {
		return PullResult{Branch: currentBranch, DefaultBranch: defaultBranch}, err
	}
	remoteTip = strings.TrimSpace(remoteTip)
	if head == remoteTip {
		return PullResult{Branch: currentBranch, DefaultBranch: defaultBranch, SkippedReason: "up to date"}, nil
	}
	if _, err := runGit(ctx, directory, "merge-base", "--is-ancestor", remoteTip, head); err == nil {
		return PullResult{Branch: currentBranch, DefaultBranch: defaultBranch, SkippedReason: "ahead of origin"}, nil
	} else if ctx.Err() != nil || projectid.IsGitContextError(err) {
		return PullResult{Branch: currentBranch, DefaultBranch: defaultBranch}, err
	}
	if _, err := runGit(ctx, directory, "merge-base", "--is-ancestor", head, remoteTip); err != nil {
		if ctx.Err() != nil || projectid.IsGitContextError(err) {
			return PullResult{Branch: currentBranch, DefaultBranch: defaultBranch}, err
		}
		return PullResult{Branch: currentBranch, DefaultBranch: defaultBranch, SkippedReason: "diverged from origin"}, nil
	}
	// Re-check branch, cleanliness, and cancellation right before fast-forwarding
	// in case the user modified files or disabled auto-pull while fetch ran.
	if err := ctx.Err(); err != nil {
		return PullResult{Branch: currentBranch, DefaultBranch: defaultBranch}, err
	}
	if allowMerge != nil && !allowMerge() {
		return PullResult{Branch: currentBranch, DefaultBranch: defaultBranch, SkippedReason: "auto-pull disabled"}, nil
	}
	branchNow, err := runGit(ctx, directory, "branch", "--show-current")
	if err != nil {
		return PullResult{Branch: currentBranch, DefaultBranch: defaultBranch}, err
	}
	if trimmed := strings.TrimSpace(branchNow); trimmed != defaultBranch {
		return PullResult{Branch: trimmed, DefaultBranch: defaultBranch, SkippedReason: "not on default branch"}, nil
	}
	statusNow, err := runGit(ctx, directory, "status", "--porcelain", "--untracked-files=normal")
	if err != nil {
		return PullResult{Branch: defaultBranch, DefaultBranch: defaultBranch}, err
	}
	if strings.TrimSpace(statusNow) != "" {
		return PullResult{Branch: defaultBranch, DefaultBranch: defaultBranch, SkippedReason: "dirty working tree"}, nil
	}
	if err := ctx.Err(); err != nil {
		return PullResult{Branch: defaultBranch, DefaultBranch: defaultBranch}, err
	}
	if allowMerge != nil && !allowMerge() {
		return PullResult{Branch: defaultBranch, DefaultBranch: defaultBranch, SkippedReason: "auto-pull disabled"}, nil
	}
	if _, err := runGit(ctx, directory, "merge", "--ff-only", "--no-overwrite-ignore", "--", remoteTip); err != nil {
		return PullResult{Branch: defaultBranch, DefaultBranch: defaultBranch}, fmt.Errorf("fast-forward %s: %w", defaultBranch, err)
	}
	return PullResult{Branch: defaultBranch, DefaultBranch: defaultBranch, Pulled: true}, nil
}

func inspectCheckoutGitDir(ctx context.Context, directory string, runGit pullGitRunner) (linkedWorktree, inProgress bool, err error) {
	output, err := runGit(ctx, directory, "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir")
	if err != nil {
		return false, false, err
	}
	lines := strings.Split(strings.ReplaceAll(output, "\r\n", "\n"), "\n")
	if len(lines) < 2 {
		return false, false, nil
	}
	gitDir := strings.TrimSpace(lines[0])
	commonDir := strings.TrimSpace(lines[1])
	if gitDir == "" {
		return false, false, nil
	}
	if commonDir != "" && !sameGitPath(gitDir, commonDir) {
		return true, false, nil
	}
	markers := []string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "BISECT_LOG", "rebase-apply", "rebase-merge"}
	for _, marker := range markers {
		if _, err := os.Lstat(filepath.Join(gitDir, marker)); err == nil {
			return false, true, nil
		} else if !os.IsNotExist(err) {
			return false, false, err
		}
	}
	return false, false, nil
}

func sameGitPath(a, b string) bool {
	if infoA, errA := os.Stat(a); errA == nil {
		if infoB, errB := os.Stat(b); errB == nil {
			return os.SameFile(infoA, infoB)
		}
	}
	return filepath.Clean(a) == filepath.Clean(b)
}

func parseRemoteDefaultBranch(output string) string {
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSuffix(line, "\r")
		ref, isHead := strings.CutSuffix(line, "\tHEAD")
		if !isHead {
			continue
		}
		if branch, ok := strings.CutPrefix(ref, "ref: refs/heads/"); ok && branch != "" {
			return branch
		}
	}
	return ""
}

func pullGit(ctx context.Context, directory string, args ...string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	gitArgs := append([]string{"-C", directory, "-c", "core.fsmonitor=false", "-c", "core.hooksPath=" + os.DevNull}, args...)
	command := exec.CommandContext(ctx, "git", gitArgs...)
	hidewindow.Apply(command)
	env := make([]string, 0, len(os.Environ())+1)
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "GIT_") {
			env = append(env, entry)
		}
	}
	command.Env = append(env, "GIT_TERMINAL_PROMPT=0")
	command.WaitDelay = 100 * time.Millisecond
	output, err := command.CombinedOutput()
	if err != nil {
		if ctx.Err() != nil {
			return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), ctx.Err())
		}
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(output)))
	}
	return strings.TrimRight(string(output), "\r\n"), nil
}
