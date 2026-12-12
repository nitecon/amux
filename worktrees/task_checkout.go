package worktrees

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
)

const DefaultMaxRepositoryBytes int64 = 500_000_000

const managedWorktreeMarker = "amux-managed-worktree"

type TaskCheckoutRequest struct {
	Path, Branch, BaseBranch, BaseCommit string
	IntegrationCommit, IntegrationTarget string
	Published, LargeRepository           bool
	// OwnedFollowUp is set only after verifying a saved conversation's owner,
	// generation and native session. It does not authorize adopting another
	// worker's checkout.
	OwnedFollowUp                  bool
	HandoffID, HandoffCommit       string
	ExactBase                      bool
	BaseFallback                   string
	RecoveryBranch, RecoveryCommit string
}

// WorktreeRoot returns the durable root shared by provisioning and maintenance.
func WorktreeRoot(projectsDirectory, explicitRoot string) (string, error) {
	if explicitRoot != "" {
		return filepath.Abs(explicitRoot)
	}
	if projectsDirectory != "" {
		return filepath.Abs(filepath.Join(projectsDirectory, ".amux", "worktrees"))
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".amux", "worktrees"), nil
}

func TaskWorktreePath(root, project, task string) (string, error) {
	if !filepath.IsAbs(root) || !filepath.IsLocal(project) || filepath.Base(project) != project || strings.ContainsAny(project, "/\\:?#%\"<>|*") || project == "." {
		return "", fmt.Errorf("invalid managed worktree root or project")
	}
	id, err := uuid.Parse(task)
	if err != nil || id.String() != task {
		return "", fmt.Errorf("managed worktrees require a canonical task UUID")
	}
	return filepath.Join(root, project, task), nil
}

// LockCheckout reserves the checkout for execution or cleanup. Close the
// returned file to release it.
func (w *Worktrees) LockCheckout() (*os.File, error) {
	return lockCheckout(w.directory, ".amux-checkout.lock")
}

// LockCheckoutMutation serializes Git operations, including submissions from
// inside a running worker. Cleanup holds both locks before touching Git.
func (w *Worktrees) LockCheckoutMutation() (*os.File, error) {
	return lockCheckout(w.directory, ".amux-checkout-git.lock")
}

func lockCheckout(directory, suffix string) (*os.File, error) {
	parent, name := filepath.Dir(directory), filepath.Base(directory)
	path, err := projectid.CanonicalDirectory(parent)
	if err != nil {
		return nil, err
	}
	file, err := projectid.OpenReservation(filepath.Join(path, "."+name+suffix))
	if err != nil {
		return nil, err
	}
	if err := projectid.TryReservationLock(file); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("checkout is in use at %s: %w", directory, err)
	}
	return file, nil
}

func gitValue(ctx context.Context, directory string, args ...string) (string, error) {
	value, err := projectid.ObserveGit(ctx, directory, args...)
	return strings.TrimRight(value, "\r\n"), err
}

func commonGitDirectory(ctx context.Context, directory string) (string, error) {
	path, err := gitValue(ctx, directory, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", err
	}
	return projectid.CanonicalDirectory(path)
}

// RepositoryExceedsLimit counts only Git data and external LFS storage. It
// stops once the limit is exceeded, since larger repositories use the same path.
func (w *Worktrees) RepositoryExceedsLimit(ctx context.Context, limit int64) (bool, error) {
	directory := w.directory
	if limit == 0 {
		limit = DefaultMaxRepositoryBytes
	}
	gitDirectory, err := commonGitDirectory(ctx, directory)
	if err != nil {
		return false, err
	}
	lfs, err := gitValue(ctx, directory, "config", "--get", "lfs.storage")
	if projectid.IsGitContextError(err) {
		return false, err
	}
	if lfs == "" {
		lfs = "lfs"
	}
	roots := []string{gitDirectory}
	if !filepath.IsAbs(lfs) {
		lfs = filepath.Join(gitDirectory, lfs)
	}
	if lfs, err = projectid.CanonicalDirectory(lfs); err == nil {
		if filepathWithin(lfs, gitDirectory) {
			roots = []string{lfs}
		} else if !filepathWithin(gitDirectory, lfs) {
			roots = append(roots, lfs)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	overLimit := errors.New("repository exceeds configured size limit")
	for _, root := range roots {
		err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if err = ctx.Err(); err != nil {
				return err
			}
			if !entry.Type().IsRegular() {
				return nil
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			limit -= info.Size()
			if limit < 0 {
				return overLimit
			}
			return nil
		})
		if errors.Is(err, overLimit) {
			return true, nil
		}
		if err != nil {
			return false, err
		}
	}
	return false, nil
}

func filepathWithin(parent, child string) bool {
	relative, err := filepath.Rel(parent, child)
	return err == nil && filepath.IsLocal(relative)
}

func (w *Worktrees) RemoteDefaultBranch(ctx context.Context) (string, error) {
	directory := w.directory
	value, err := gitValue(ctx, directory, "ls-remote", "--symref", "origin", "HEAD")
	if err != nil {
		return "", fmt.Errorf("read origin default branch: %w", err)
	}
	first, _, _ := strings.Cut(value, "\n")
	ref, isHead := strings.CutSuffix(first, "\tHEAD")
	branch, isBranch := strings.CutPrefix(ref, "ref: refs/heads/")
	if !isHead || !isBranch || branch == "" {
		return "", fmt.Errorf("origin has no default branch")
	}
	return branch, nil
}

func (w *Worktrees) ValidatePushRepository(ctx context.Context, repository string) error {
	directory := w.directory
	configured, err := gitValue(ctx, directory, "config", "--local", "--get-all", "remote.origin.url")
	if err != nil || strings.ContainsAny(configured, "\r\n") {
		return fmt.Errorf("origin must have one configured fetch URL")
	}
	remote, err := projectid.CanonicalRemote(configured)
	if err != nil || remote != repository {
		return fmt.Errorf("origin fetch URL does not match the task repository")
	}
	fetchURL, err := gitValue(ctx, directory, "remote", "get-url", "origin")
	if err != nil {
		return err
	}
	pushURL, err := gitValue(ctx, directory, "remote", "get-url", "--push", "--all", "origin")
	if err != nil || strings.ContainsAny(pushURL, "\r\n") {
		return fmt.Errorf("origin must have one configured push URL")
	}
	// Git may apply the same transport rewrite to both URLs, for example
	// when a machine accesses the canonical remote through a mirror.
	if fetchURL == pushURL {
		return nil
	}
	remote, err = projectid.CanonicalRemote(pushURL)
	if err != nil || remote != repository {
		return fmt.Errorf("origin push URL does not match the task repository")
	}
	return nil
}

func remoteBranchTip(ctx context.Context, directory, branch string) (string, error) {
	ref := "refs/heads/" + branch
	value, err := gitValue(ctx, directory, "ls-remote", "--refs", "origin", ref)
	if err != nil {
		return "", fmt.Errorf("read origin branch %q: %w", branch, err)
	}
	if value == "" {
		return "", nil
	}
	tip, name, ok := strings.Cut(value, "\t")
	if !ok || name != ref || !validCommit(tip) {
		return "", fmt.Errorf("unexpected origin response for branch %q", branch)
	}
	tracking := "refs/remotes/origin/" + branch
	if _, err := gitValue(ctx, directory, "fetch", "--no-tags", "origin", "+"+ref+":"+tracking); err != nil {
		return "", fmt.Errorf("fetch origin branch %q: %w", branch, err)
	}
	fetched, err := gitValue(ctx, directory, "rev-parse", "--verify", tracking)
	if err != nil || fetched != tip {
		return "", fmt.Errorf("origin branch %q moved during fetch", branch)
	}
	return tip, nil
}

func validCommit(commit string) bool {
	return (len(commit) == 40 || len(commit) == 64) && strings.Trim(commit, "0123456789abcdef") == ""
}

func (w *Worktrees) ValidateTaskBranch(ctx context.Context, branch string) error {
	directory := w.directory
	if _, err := gitValue(ctx, directory, "check-ref-format", "refs/heads/"+branch); err != nil {
		return fmt.Errorf("invalid task branch %q: %w", branch, err)
	}
	return nil
}

// EnsureTaskCheckout provisions or updates a checkout under its execution and
// mutation locks. The caller holds the returned execution lock for the entire
// provider lifetime. Worktree branches are pushed before execution starts.
func (w *Worktrees) EnsureTaskCheckout(ctx context.Context, request TaskCheckoutRequest) (*os.File, error) {
	if err := w.ValidateTaskBranch(ctx, request.Branch); err != nil {
		return nil, err
	}
	if request.BaseBranch != "" {
		if _, err := gitValue(ctx, w.directory, "check-ref-format", "refs/heads/"+request.BaseBranch); err != nil {
			return nil, fmt.Errorf("invalid task base branch %q", request.BaseBranch)
		}
	}
	if request.BaseFallback != "" {
		if _, err := gitValue(ctx, w.directory, "check-ref-format", "refs/heads/"+request.BaseFallback); err != nil {
			return nil, fmt.Errorf("invalid fallback base branch %q: %w", request.BaseFallback, err)
		}
	}
	if request.BaseCommit != "" && !validCommit(request.BaseCommit) {
		return nil, fmt.Errorf("invalid task base commit")
	}
	if request.RecoveryCommit != "" {
		if _, err := gitValue(ctx, w.directory, "check-ref-format", "refs/heads/"+request.RecoveryBranch); err != nil || !validCommit(request.RecoveryCommit) {
			return nil, fmt.Errorf("invalid checkout recovery binding")
		}
	}
	if request.IntegrationCommit != "" {
		if _, err := gitValue(ctx, w.directory, "check-ref-format", "refs/heads/"+request.IntegrationTarget); err != nil || !validCommit(request.IntegrationCommit) {
			return nil, fmt.Errorf("invalid approved integration binding")
		}
	}
	if request.LargeRepository {
		request.Path = w.directory
	} else if err := os.MkdirAll(filepath.Dir(request.Path), 0700); err != nil {
		return nil, fmt.Errorf("create durable worktree root: %w", err)
	}
	lease, err := New(request.Path).LockCheckout()
	if err != nil {
		return nil, err
	}
	if err := w.ensureTaskCheckout(ctx, request, lease); err != nil {
		_ = lease.Close()
		return nil, err
	}
	return lease, nil
}

// ReserveDefaultCheckout checks the existing checkout before a worker adopts a
// large-repository task. It retains the exclusive lease through adoption.
func (w *Worktrees) ReserveDefaultCheckout(ctx context.Context, branch string) (*os.File, error) {
	lease, err := w.LockCheckout()
	if err != nil {
		return nil, err
	}
	if err := w.checkDefaultCheckout(ctx, branch); err != nil {
		_ = lease.Close()
		return nil, err
	}
	return lease, nil
}

func (w *Worktrees) checkDefaultCheckout(ctx context.Context, branch string) error {
	directory := w.directory
	mutation, err := w.LockCheckoutMutation()
	if err != nil {
		return err
	}
	defer mutation.Close()
	head, _, err := validateTaskCheckout(ctx, directory, directory, branch, true, false, nil)
	if err != nil {
		return err
	}
	tip, err := remoteBranchTip(ctx, directory, branch)
	if err != nil {
		return err
	}
	if tip == "" {
		return fmt.Errorf("origin default branch %q is missing", branch)
	}
	if _, err := gitValue(ctx, directory, "merge-base", "--is-ancestor", head, tip); err != nil {
		return fmt.Errorf("default checkout at %s has unpublished or divergent commits", directory)
	}
	return nil
}

// UpdateReservedDefaultCheckout brings a large repository up to date while the
// caller holds the lease acquired before adoption.
func (w *Worktrees) UpdateReservedDefaultCheckout(ctx context.Context, request TaskCheckoutRequest, lease *os.File) error {
	expected := filepath.Join(filepath.Dir(w.directory), "."+filepath.Base(w.directory)+".amux-checkout.lock")
	if !request.LargeRepository || w.directory != request.Path || lease.Name() != expected {
		return fmt.Errorf("the checkout reservation is for the default branch")
	}
	if _, err := lease.Stat(); err != nil {
		return err
	}
	return w.ensureTaskCheckout(ctx, request, lease)
}

func (w *Worktrees) ensureTaskCheckout(ctx context.Context, request TaskCheckoutRequest, lease *os.File) error {
	mutation, err := New(request.Path).LockCheckoutMutation()
	if err != nil {
		return err
	}
	defer mutation.Close()
	directory, path, branch := w.directory, request.Path, request.Branch
	handoffMarker, err := pendingHandoffMarker(ctx, directory, request)
	if err != nil {
		return err
	}
	ref := "refs/heads/" + branch
	_, statErr := os.Lstat(path)
	exists := statErr == nil
	if statErr != nil && !errors.Is(statErr, fs.ErrNotExist) {
		return statErr
	}
	var head string
	var dirty bool
	var intent *checkoutIntent
	if !request.LargeRepository {
		intent, err = readCheckoutIntent(lease)
		if err != nil {
			return err
		}
		if intent != nil {
			binding, err := checkoutIntentBinding(ctx, directory, path, branch)
			if err != nil || !intent.matches(binding) {
				return errors.New("checkout creation intent does not match the requested checkout")
			}
		}
	}
	if exists {
		managed := request.LargeRepository || New(path).IsManagedWorktree(ctx)
		intentLocked := false
		if intent != nil {
			intentLocked, err = checkoutIntentLock(ctx, path, *intent)
			if err != nil || (!managed && !intentLocked) {
				return fmt.Errorf("checkout creation intent does not own the Git worktree: %v", err)
			}
		}
		ownedResume := request.OwnedFollowUp && request.Published && !request.LargeRepository && managed && intent == nil && handoffMarker == ""
		var integration *integrationMerge
		if request.IntegrationCommit != "" && managed && intent == nil && handoffMarker == "" {
			target, err := remoteBranchTip(ctx, directory, request.IntegrationTarget)
			if err != nil {
				return err
			}
			if target != "" {
				integration = &integrationMerge{submitted: request.IntegrationCommit, target: target}
			}
		}
		head, dirty, err = validateTaskCheckout(ctx, directory, path, branch, request.LargeRepository || (!managed && intentLocked), ownedResume, integration)
		if err != nil {
			return err
		}
		if intent != nil && !managed && head != intent.Head && head != intent.Base {
			return errors.New("checkout creation intent does not match checkout commit")
		}
		if intent != nil && managed {
			if err := finishCheckoutIntent(ctx, directory, path, lease, *intent); err != nil {
				return err
			}
			intent = nil
		}
	}
	tip, err := remoteBranchTip(ctx, directory, branch)
	if err != nil {
		return err
	}
	var recovered string
	if tip == "" && request.Published && !request.LargeRepository && request.RecoveryCommit != "" {
		verified, err := commitOnRemoteBranch(ctx, directory, request.RecoveryBranch, request.RecoveryCommit)
		if !verified && request.RecoveryBranch == request.BaseBranch && request.BaseFallback != "" && request.BaseFallback != request.RecoveryBranch {
			verified, err = commitOnRemoteBranch(ctx, directory, request.BaseFallback, request.RecoveryCommit)
		}
		if !verified {
			message := fmt.Sprintf("published branch %q is missing from origin and required commit %s is unavailable on %q", branch, request.RecoveryCommit, request.RecoveryBranch)
			if err != nil {
				return fmt.Errorf("%s: %w", message, err)
			}
			return errors.New(message)
		}
		recovered = request.RecoveryCommit
	}
	if tip == "" && recovered == "" && (request.Published || request.LargeRepository) {
		return fmt.Errorf("published branch %q is missing from origin", branch)
	}
	publishedTip := tip
	if recovered != "" {
		publishedTip = recovered
	}
	if request.IntegrationCommit != "" && publishedTip != request.IntegrationCommit {
		return fmt.Errorf("published branch %q moved since submission", branch)
	}
	if request.LargeRepository && request.ExactBase && request.BaseCommit != "" && publishedTip != request.BaseCommit {
		return fmt.Errorf("review requires commit %s, but the large repository must stay on the current default branch %q at %s", request.BaseCommit, branch, publishedTip)
	}
	if handoffMarker != "" && (publishedTip == "" || (request.HandoffCommit != "" && publishedTip != request.HandoffCommit)) {
		return fmt.Errorf("published branch %q does not match handoff commit %s", branch, request.HandoffCommit)
	}
	base := publishedTip
	if recovered == "" && (tip == "" || request.ExactBase || request.LargeRepository && request.BaseCommit != "") {
		base, err = remoteBranchTip(ctx, directory, request.BaseBranch)
		if err != nil {
			return err
		}
		if request.BaseCommit != "" && request.ExactBase && request.BaseFallback != "" && request.BaseFallback != request.BaseBranch {
			_, ancestryErr := gitValue(ctx, directory, "merge-base", "--is-ancestor", request.BaseCommit, base)
			if base == "" || ancestryErr != nil {
				fallback, err := remoteBranchTip(ctx, directory, request.BaseFallback)
				if err != nil {
					return fmt.Errorf("cannot verify required commit %s for base branch %q on %q: %w", request.BaseCommit, request.BaseBranch, request.BaseFallback, err)
				}
				if fallback != "" {
					base = fallback
				}
			}
		}
		if base == "" {
			if request.BaseCommit != "" {
				return fmt.Errorf("origin base branch %q is missing and required commit %s cannot be verified", request.BaseBranch, request.BaseCommit)
			}
			return fmt.Errorf("origin base branch %q is missing", request.BaseBranch)
		}
		if request.BaseCommit != "" {
			if _, err := gitValue(ctx, directory, "merge-base", "--is-ancestor", request.BaseCommit, base); err != nil {
				return fmt.Errorf("submitted commit %s is unavailable on origin branch %q", request.BaseCommit, request.BaseBranch)
			}
			if request.ExactBase && !request.LargeRepository {
				base = request.BaseCommit
			}
		}
	}
	if tip != "" && tip != base {
		if _, err := gitValue(ctx, directory, "merge-base", "--is-ancestor", tip, base); err != nil {
			return fmt.Errorf("origin branch %q cannot fast-forward to the submitted commit", branch)
		}
	}
	if intent != nil && intent.Base != base {
		return errors.New("checkout creation intent does not match the current base")
	}
	if dirty {
		// Pending work is never stranded when the checkout and its published
		// branch are only ahead of or behind each other: the session starts on
		// the untouched checkout and reconciles there. Submission vets history.
		if base != tip {
			return fmt.Errorf("checkout at %s has pending changes and requires a different published commit", path)
		}
		if head != tip {
			_, behind := gitValue(ctx, path, "merge-base", "--is-ancestor", head, tip)
			_, ahead := gitValue(ctx, path, "merge-base", "--is-ancestor", tip, head)
			if behind != nil && ahead != nil {
				return fmt.Errorf("checkout at %s has pending changes and requires a different published commit", path)
			}
		}
		return nil
	}
	if !exists {
		local, localErr := gitValue(ctx, directory, "rev-parse", "--verify", ref)
		expectedHead := base
		if localErr == nil {
			expectedHead = local
			if local != base && local != tip {
				if _, err := gitValue(ctx, directory, "merge-base", "--is-ancestor", local, base); err != nil {
					if projectid.IsGitContextError(err) {
						return err
					}
					return fmt.Errorf("local branch %q has unpublished commits", branch)
				}
			}
		} else if projectid.IsGitContextError(localErr) {
			return localErr
		}
		if intent == nil {
			binding, err := checkoutIntentBinding(ctx, directory, path, branch)
			if err != nil {
				return err
			}
			binding.Base, binding.Head, binding.Nonce = base, expectedHead, uuid.NewString()
			if err := writeCheckoutIntent(lease, binding); err != nil {
				return fmt.Errorf("save checkout creation intent: %w", err)
			}
			intent = &binding
		} else if intent.Head != expectedHead {
			return errors.New("checkout creation intent does not match local branch")
		}
		command := []string{"worktree", "add", "--lock", "--reason=amux:" + intent.Nonce}
		if localErr == nil {
			command = append(command, "--", path, branch)
		} else {
			command = append(command, "-b", branch, "--", path, base)
		}
		if _, err := gitValue(ctx, directory, command...); err != nil {
			return fmt.Errorf("create task worktree at %s: %w", path, err)
		}
		head, err = gitValue(ctx, path, "rev-parse", "--verify", "HEAD")
		if err != nil {
			return err
		}
		locked, err := checkoutIntentLock(ctx, path, *intent)
		if err != nil || !locked || head != intent.Head {
			return fmt.Errorf("created checkout does not match its intent: %v", err)
		}
	}
	if head != base {
		if _, err := gitValue(ctx, path, "merge-base", "--is-ancestor", head, base); err != nil {
			if request.IntegrationCommit != "" && base == request.IntegrationCommit {
				target, err := remoteBranchTip(ctx, directory, request.IntegrationTarget)
				if err == nil && target != "" && New(path).VerifyIntegrationHead(ctx, base, target, head) == nil {
					return nil
				}
			}
			return fmt.Errorf("checkout at %s has unpublished or divergent commits", path)
		}
		if _, err := gitValue(ctx, path, "merge", "--ff-only", base); err != nil {
			return fmt.Errorf("fast-forward checkout at %s: %w", path, err)
		}
	}
	if request.LargeRepository {
		return finishHandoff(handoffMarker)
	}
	if err := markManagedWorktree(ctx, path); err != nil {
		return err
	}
	if intent != nil {
		if err := finishCheckoutIntent(ctx, directory, path, lease, *intent); err != nil {
			return err
		}
	}
	if tip != base {
		args := []string{"push", "--set-upstream"}
		if tip == "" {
			args = append(args, "--force-with-lease="+ref+":")
		}
		if _, err := gitValue(ctx, path, append(args, "origin", ref+":"+ref)...); err != nil {
			return fmt.Errorf("publish task branch %q on origin: %w", branch, err)
		}
	}
	if _, err := gitValue(ctx, path, "branch", "--set-upstream-to=origin/"+branch, branch); err != nil {
		return fmt.Errorf("set upstream for task branch %q: %w", branch, err)
	}
	return finishHandoff(handoffMarker)
}

func commitOnRemoteBranch(ctx context.Context, directory, branch, commit string) (bool, error) {
	tip, err := remoteBranchTip(ctx, directory, branch)
	if err != nil || tip == "" {
		return false, err
	}
	_, err = gitValue(ctx, directory, "merge-base", "--is-ancestor", commit, tip)
	if projectid.IsGitContextError(err) {
		return false, err
	}
	return err == nil, nil
}

func pendingHandoffMarker(ctx context.Context, directory string, request TaskCheckoutRequest) (string, error) {
	if request.HandoffID == "" {
		return "", nil
	}
	id, err := uuid.Parse(request.HandoffID)
	if err != nil || id == uuid.Nil || id.String() != request.HandoffID || (request.HandoffCommit != "" && !validCommit(request.HandoffCommit)) {
		return "", fmt.Errorf("invalid task handoff operation or commit")
	}
	common, err := commonGitDirectory(ctx, directory)
	if err != nil {
		return "", err
	}
	marker := filepath.Join(common, "amux-handoffs", request.HandoffID)
	if info, err := os.Lstat(marker); err == nil && info.Mode().IsRegular() {
		return "", nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("invalid handoff state at %s", marker)
	}
	return marker, nil
}

func finishHandoff(marker string) error {
	if marker == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(marker), 0700); err != nil {
		return err
	}
	return os.WriteFile(marker, []byte("applied\n"), 0600)
}

// VerifyIntegrationHead accepts the approved submission and first-parent merge
// commits that integrate only ancestors of the current target branch.
func (w *Worktrees) VerifyIntegrationHead(ctx context.Context, submitted, target, head string) error {
	directory := w.directory
	if head == submitted {
		return nil
	}
	history, err := gitValue(ctx, directory, "rev-list", "--first-parent", "--parents", submitted+".."+head)
	if err != nil {
		return err
	}
	anchor := head
	for _, line := range strings.Split(history, "\n") {
		commit := strings.Fields(line)
		if len(commit) != 3 || commit[0] != anchor {
			return errors.New("integration checkout contains local changes outside the approved submission and target merges")
		}
		if _, err := gitValue(ctx, directory, "merge-base", "--is-ancestor", commit[2], target); err != nil {
			return errors.New("integration checkout contains local changes outside the approved submission and target merges")
		}
		anchor = commit[1]
	}
	if anchor != submitted {
		return errors.New("integration checkout does not descend from the approved submission")
	}
	return nil
}

// integrationMerge identifies the approved submission and current target tip
// for an integration checkout, whose target merge submit_work may have left
// unfinished for the agent to resolve.
type integrationMerge struct{ submitted, target string }

// unfinishedTargetMerge reports whether the checkout holds only an unfinished
// merge of the integration target over a verified integration head. The
// session must start on it so the agent can resolve or abort the merge.
func unfinishedTargetMerge(ctx context.Context, path string, integration *integrationMerge) bool {
	if integration == nil {
		return false
	}
	for _, name := range []string{"CHERRY_PICK_HEAD", "REVERT_HEAD", "rebase-apply", "rebase-merge", "sequencer"} {
		gitPath, err := gitValue(ctx, path, "rev-parse", "--path-format=absolute", "--git-path", name)
		if err != nil {
			return false
		}
		if _, err := os.Lstat(gitPath); !errors.Is(err, fs.ErrNotExist) {
			return false
		}
	}
	merging, err := gitValue(ctx, path, "rev-parse", "--verify", "--quiet", "MERGE_HEAD^{commit}")
	if err != nil {
		return false
	}
	if _, err := gitValue(ctx, path, "merge-base", "--is-ancestor", merging, integration.target); err != nil {
		return false
	}
	head, err := gitValue(ctx, path, "rev-parse", "--verify", "HEAD")
	return err == nil && New(path).VerifyIntegrationHead(ctx, integration.submitted, integration.target, head) == nil
}

func validateTaskCheckout(ctx context.Context, directory, path, branch string, allowUnmarked, allowDirty bool, integration *integrationMerge) (string, bool, error) {
	canonical, err := projectid.CanonicalDirectory(path)
	if err != nil {
		return "", false, err
	}
	root, err := gitValue(ctx, path, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", false, err
	}
	root, err = projectid.CanonicalDirectory(root)
	if err != nil || root != canonical {
		return "", false, fmt.Errorf("%s is not a checkout root", path)
	}
	main, err := commonGitDirectory(ctx, directory)
	if err != nil {
		return "", false, err
	}
	linked, err := commonGitDirectory(ctx, path)
	if err != nil || linked != main || (!allowUnmarked && !New(path).IsManagedWorktree(ctx)) {
		return "", false, fmt.Errorf("%s is not this repository's managed worktree", path)
	}
	current, err := gitValue(ctx, path, "symbolic-ref", "--short", "HEAD")
	if err != nil || current != branch {
		return "", false, fmt.Errorf("checkout at %s must be on branch %q", path, branch)
	}
	if unfinishedTargetMerge(ctx, path, integration) {
		head, err := gitValue(ctx, path, "rev-parse", "--verify", "HEAD")
		return head, true, err
	}
	status, err := gitValue(ctx, path, "-c", "core.fsmonitor=false", "status", "--porcelain", "--untracked-files=all")
	if err != nil || (status != "" && !allowDirty) {
		return "", false, fmt.Errorf("checkout at %s has pending changes or unreadable status", path)
	}
	if status != "" {
		unmerged, err := gitValue(ctx, path, "ls-files", "--unmerged")
		if err != nil || unmerged != "" {
			return "", false, fmt.Errorf("checkout at %s has unresolved or unreadable index entries", path)
		}
	}
	for _, name := range []string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "rebase-apply", "rebase-merge", "sequencer"} {
		gitPath, err := gitValue(ctx, path, "rev-parse", "--path-format=absolute", "--git-path", name)
		if err != nil {
			return "", false, err
		}
		if _, err := os.Lstat(gitPath); !errors.Is(err, fs.ErrNotExist) {
			return "", false, fmt.Errorf("checkout at %s has an unfinished Git operation", path)
		}
	}
	head, err := gitValue(ctx, path, "rev-parse", "--verify", "HEAD")
	return head, status != "", err
}

func markManagedWorktree(ctx context.Context, directory string) error {
	path, err := gitValue(ctx, directory, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return err
	}
	return storage.SaveAsset(ctx, filepath.Join(path, managedWorktreeMarker), func(w io.Writer) error {
		_, err := io.WriteString(w, "managed\n")
		return err
	})
}

func (w *Worktrees) IsManagedWorktree(ctx context.Context) bool {
	directory := w.directory
	gitDir, err := gitValue(ctx, directory, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return false
	}
	common, err := commonGitDirectory(ctx, directory)
	if err != nil || gitDir == common || !filepathWithin(filepath.Join(common, "worktrees"), gitDir) {
		return false
	}
	marker, err := os.Lstat(filepath.Join(gitDir, managedWorktreeMarker))
	return err == nil && marker.Mode().IsRegular()
}
