package worksubmission

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	gatewayclient "github.com/nitecon/amux/gateway/client"
	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worktrees"
)

var fullCommitID = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

func boundCheckout(ctx context.Context, root string, binding *storage.TaskCheckoutBinding) (*repo, error) {
	identity, err := projectid.ResolveCheckout(ctx, root)
	if err != nil || identity.Upstream != binding.Repository || filepath.Clean(identity.Directory) != filepath.Clean(root) {
		return nil, errors.New("checkout root does not match the bound task repository")
	}
	repository := &repo{root: root}
	if binding.Remote != "origin" {
		return nil, errors.New("managed task checkouts use origin")
	}
	if err := worktrees.New(root).ValidatePushRepository(ctx, binding.Repository); err != nil {
		return nil, err
	}
	branch, err := repository.git(ctx, "symbolic-ref", "--quiet", "--short", "HEAD")
	if err != nil || branch != binding.Branch {
		return nil, fmt.Errorf("checkout must be on the bound branch %s", binding.Branch)
	}
	upstream, err := repository.upstream(ctx)
	if err != nil || upstream.remote != binding.Remote || upstream.branch() != binding.Branch {
		return nil, fmt.Errorf("upstream must match the bound remote branch %s/%s", binding.Remote, binding.Branch)
	}
	return repository, nil
}

// VerifyTaskReview checks that the local checkout still represents the
// published commit the gateway assigned to this review.
func VerifyTaskReview(ctx context.Context, client *gatewayclient.Client, project, id, root string) error {
	task, err := client.Task(ctx, project, id)
	if err != nil {
		return err
	}
	binding, err := client.TaskCheckoutBinding(ctx, project, id)
	if err != nil {
		return err
	}
	if binding == nil && task.CheckoutCommit == "" {
		return nil
	}
	if binding == nil || binding.RequiredCommit == "" {
		if task.CheckoutCommit == "" && !task.IntegrationEvaluation && !slices.Contains(task.Labels, "task-review") {
			return nil
		}
		return errors.New("review must run in its bound checkout")
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return err
	}
	lock, err := worktrees.New(root).LockCheckoutMutation()
	if err != nil {
		return err
	}
	defer lock.Close()
	repository, err := boundCheckout(ctx, root, binding)
	if err != nil {
		return err
	}
	status, err := repository.git(ctx, "status", "--porcelain=v1", "--untracked-files=all")
	if err != nil {
		return err
	}
	if status != "" {
		return errors.New("publish or resolve checkout changes before finishing review")
	}
	head, err := repository.git(ctx, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return err
	}
	exact := !task.IntegrationEvaluation
	if (exact && head != binding.RequiredCommit) || (!exact && !repository.isAncestor(ctx, binding.RequiredCommit, head)) {
		return fmt.Errorf("review checkout must contain published commit %s", binding.RequiredCommit)
	}
	if task.MergedCommit != "" {
		return repository.verifyPublished(ctx, binding.Remote, binding.BaseBranch, task.MergedCommit, false)
	}
	err = repository.verifyPublished(ctx, binding.Remote, binding.BaseBranch, binding.RequiredCommit, false)
	if err != nil && exact && binding.IntegrationTarget != binding.BaseBranch {
		if fallbackErr := repository.verifyPublished(ctx, binding.Remote, binding.IntegrationTarget, binding.RequiredCommit, false); fallbackErr == nil {
			return nil
		}
	}
	return err
}

// Fetch the advertised branch and keep its exact object ID local so ancestry
// checks cannot accidentally use stale tracking references.
func (r *repo) fetchBranch(ctx context.Context, remote, branch string) (string, error) {
	ref := "refs/heads/" + branch
	if _, err := r.git(ctx, "check-ref-format", ref); err != nil {
		return "", fmt.Errorf("invalid integration branch %q", branch)
	}
	if _, err := r.git(ctx, "fetch", "--no-tags", "--", remote, ref); err != nil {
		return "", fmt.Errorf("fetch published branch %s: %w", branch, err)
	}
	fetched, err := r.git(ctx, "rev-parse", "--verify", "FETCH_HEAD^{commit}")
	if err != nil {
		return "", err
	}
	advertised, err := r.git(ctx, "ls-remote", "--exit-code", "--refs", "--", remote, ref)
	if err != nil {
		return "", fmt.Errorf("verify published branch %s: %w", branch, err)
	}
	commit, name, ok := strings.Cut(advertised, "\t")
	if !ok || name != ref || commit != fetched || !fullCommitID.MatchString(commit) {
		return "", fmt.Errorf("remote branch %s changed during verification; fetch again", branch)
	}
	return commit, nil
}

func (r *repo) verifyPublished(ctx context.Context, remote, branch, commit string, exact bool) error {
	tip, err := r.fetchBranch(ctx, remote, branch)
	if err != nil {
		return err
	}
	if tip != commit && (exact || !r.isAncestor(ctx, commit, tip)) {
		return fmt.Errorf("published branch %s no longer matches commit %s", branch, commit)
	}
	return nil
}

// A task may advance to the current integration target before its changes are
// committed. Only that published tip is allowed beyond the known task tip.
func (r *repo) verifySubmissionBase(ctx context.Context, binding *storage.TaskCheckoutBinding) (string, error) {
	head, err := r.git(ctx, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return "", err
	}
	expected, err := r.git(ctx, "rev-parse", "--verify", "@{upstream}^{commit}")
	if err != nil {
		return "", err
	}
	if err := r.verifyPublished(ctx, binding.Remote, binding.Branch, expected, true); err != nil {
		return "", err
	}
	if head != expected {
		target, err := r.fetchBranch(ctx, binding.Remote, binding.IntegrationTarget)
		if err != nil {
			return "", err
		}
		if head != target || !r.isAncestor(ctx, expected, head) {
			return "", errors.New("submission HEAD must match the published task tip or fast-forward it to the current integration target")
		}
	}
	return expected, nil
}

// committedSubmission presents task commits that are already published on the
// task branch, such as rework pushed after a review, as a new submission. It
// returns nil when the listed files have uncommitted changes or HEAD carries
// nothing new for them, so the ordinary commit path decides. The caller
// rejects a HEAD that was already submitted.
func (r *repo) committedSubmission(ctx context.Context, binding *storage.TaskCheckoutBinding, paths []string, tip string) (*Outcome, error) {
	files, err := r.pathspecs(paths)
	if err != nil {
		return nil, err
	}
	head, err := r.git(ctx, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return nil, err
	}
	if head != tip {
		return nil, nil
	}
	uncommitted, err := r.uncommittedPaths(ctx)
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		if uncommitted[f] {
			return nil, nil
		}
	}
	target, err := r.fetchBranch(ctx, binding.Remote, binding.IntegrationTarget)
	if err != nil {
		return nil, err
	}
	if r.isAncestor(ctx, head, target) {
		return nil, nil
	}
	diff, err := r.gitRaw(ctx, "diff", "--name-only", "-z", "--no-renames", "--relative", target+"..."+head)
	if err != nil {
		return nil, err
	}
	changed := nulSet(diff)
	for _, f := range files {
		if !changed[f] {
			return nil, nil
		}
	}
	return &Outcome{Reference: head, Files: files}, nil
}

func integrateTask(ctx context.Context, client *gatewayclient.Client, input Input, task storage.Task, binding *storage.TaskCheckoutBinding, repository *repo, preferPR bool) (Receipt, error) {
	var receipt Receipt
	submission := task.Submission
	if !task.MergePending || submission == nil {
		return receipt, errors.New("the task has no approved merge pending")
	}
	if submission.Target != binding.IntegrationTarget {
		return receipt, errors.New("approved submission does not match the bound integration target")
	}
	commit, err := repository.publishBoundIntegration(ctx, binding, *submission, preferPR)
	if err != nil {
		if !errors.Is(err, errIntegrationTargetMoved) && !errors.Is(err, errPackagingPending) && !task.WaitingOnUser && ctx.Err() == nil {
			question := fmt.Sprintf("Integration into %s is blocked. How should this task proceed? %v", submission.Target, err)
			if _, askErr := client.AskTaskQuestion(ctx, input.Project, task.ID, question, nil, input.Origin); askErr != nil {
				return receipt, errors.Join(err, fmt.Errorf("record blocked task question: %w", askErr))
			}
		}
		return receipt, err
	}
	receipt = Receipt{TaskID: task.ID, Reference: commit}
	_, err = client.TaskUpdate(ctx, input.Project, task.ID, storage.TaskWorkflowUpdate{
		MergeResult: &storage.TaskMergeResult{SubmissionCommit: submission.Commit, MergedCommit: commit},
	}, input.Origin, input.Goal)
	if err != nil {
		return receipt, fmt.Errorf("merge %s is published, but recording it failed; retry integration to reconcile the remote: %w", commit, err)
	}
	return receipt, nil
}

func (r *repo) publishBoundIntegration(ctx context.Context, binding *storage.TaskCheckoutBinding, submission storage.TaskSubmission, preferPR bool) (string, error) {
	if submission.Target == binding.DefaultBranch {
		actual, err := worktrees.New(r.root).RemoteDefaultBranch(ctx)
		if err != nil {
			return "", err
		}
		if actual != binding.DefaultBranch {
			return "", fmt.Errorf("the repository default branch changed from %s to %s", binding.DefaultBranch, actual)
		}
	}
	return r.publishIntegration(ctx, binding.Repository, submission, preferPR)
}

var errIntegrationTargetMoved = errors.New("integration target moved")

func (r *repo) publishIntegration(ctx context.Context, repository string, submission storage.TaskSubmission, preferPR bool) (commit string, resultErr error) {
	status, err := r.git(ctx, "status", "--porcelain=v1", "--untracked-files=all")
	if err != nil {
		return "", err
	}
	if status != "" {
		return "", errors.New("integration checkout has uncommitted changes")
	}
	target, err := r.fetchBranch(ctx, submission.Remote, submission.Target)
	if err != nil {
		return "", err
	}
	if submission.Large {
		if !r.isAncestor(ctx, submission.Commit, target) {
			return "", fmt.Errorf("default branch no longer contains submitted commit %s", submission.Commit)
		}
		return target, nil
	}

	head, err := r.git(ctx, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return "", err
	}
	checkout := worktrees.New(r.root)
	candidateRef := ""
	if head != submission.Commit && requiresPackaging(repository, submission.Branch) {
		candidateRef = "refs/heads/amux/integration/" + strings.TrimPrefix(submission.Branch, "amux/") + "/" + head
		defer func() {
			if resultErr == nil || errors.Is(resultErr, errIntegrationTargetMoved) {
				if cleanupErr := r.removeCandidate(ctx, submission.Remote, candidateRef, head); cleanupErr != nil {
					resultErr = errors.Join(resultErr, fmt.Errorf("retire integration candidate %s: %w", candidateRef, cleanupErr))
				}
			}
		}()
	}
	if err := r.verifyPublished(ctx, submission.Remote, submission.Branch, submission.Commit, true); err != nil {
		// Hosting can delete the source branch when a pull request merges.
		if merged, inspectErr := r.integratePullRequest(ctx, repository, submission, false); inspectErr == nil && merged != "" {
			return merged, nil
		}
		return "", err
	}
	if r.isAncestor(ctx, submission.Commit, target) {
		// A previous push may have succeeded before the task state was recorded.
		if head != submission.Commit && r.isAncestor(ctx, head, target) &&
			checkout.VerifyIntegrationHead(ctx, submission.Commit, target, head) == nil {
			return head, nil
		}
		return target, nil
	}
	if err := checkout.VerifyIntegrationHead(ctx, submission.Commit, target, head); err != nil {
		return "", err
	}
	if !r.isAncestor(ctx, target, head) {
		// A pull request may have landed via squash since the previous attempt.
		if merged, err := r.integratePullRequest(ctx, repository, submission, false); err == nil && merged != "" {
			return merged, nil
		}
		return "", fmt.Errorf("%w: merge the current %s tip %s into the approved submission and verify again", errIntegrationTargetMoved, submission.Target, target)
	}
	if requiresPackaging(repository, submission.Branch) {
		// CI judges the revision being integrated: a candidate that merges the
		// current target supersedes the approved commit's own packaging run.
		if candidateRef == "" {
			if err := requireSuccessfulPackaging(ctx, r.root, submission.Commit, submission.Branch); err != nil {
				return "", err
			}
		} else {
			if _, err := r.git(ctx, "push", "--", submission.Remote, head+":"+candidateRef); err != nil {
				return "", err
			}
			if err := requireSuccessfulPackaging(ctx, r.root, head, strings.TrimPrefix(candidateRef, "refs/heads/")); err != nil {
				return "", err
			}
		}
	}
	if preferPR {
		return r.integratePullRequest(ctx, repository, submission, true)
	}
	output, err := r.pushIntegrationRef(ctx, submission, head)
	if err != nil {
		if latest, fetchErr := r.fetchBranch(ctx, submission.Remote, submission.Target); fetchErr == nil && latest != target {
			return "", fmt.Errorf("%w: merge the latest target and verify again", errIntegrationTargetMoved)
		}
		if strings.Contains(output, "[remote rejected]") {
			return r.integratePullRequest(ctx, repository, submission, true)
		}
		return "", err
	}
	if err := r.verifyPublished(ctx, submission.Remote, submission.Target, head, false); err != nil {
		return "", err
	}
	return head, nil
}

// Keep pending candidates available for retries. Retire only the ref still
// pointing at the candidate we verified, including after a settlement retry.
func (r *repo) removeCandidate(ctx context.Context, remote, ref, head string) error {
	tip, err := r.git(ctx, "ls-remote", "--refs", "--", remote, ref)
	if err != nil || tip == "" {
		return err
	}
	_, err = r.git(ctx, "push", "--force-with-lease="+ref+":"+head, "--", remote, ":"+ref)
	return err
}

func (r *repo) pushIntegrationRef(ctx context.Context, submission storage.TaskSubmission, head string) (string, error) {
	cmd := r.command(ctx, "push", "--porcelain", "--", submission.Remote, head+":refs/heads/"+submission.Target)
	var output strings.Builder
	cmd.Stdout = &output
	if err := cmd.Run(); err != nil {
		return output.String(), fmt.Errorf("publish integration to %s without force: %w", submission.Target, err)
	}
	return output.String(), nil
}

// ReconcileExternalIntegrations observes the published target without changing
// the checkout or publishing work. Fetch each target once for this pass.
func ReconcileExternalIntegrations(ctx context.Context, client *gatewayclient.Client, project, directory string) error {
	candidates, err := client.IntegrationCandidates(ctx, project)
	if err != nil || len(candidates) == 0 {
		return err
	}
	identity, err := projectid.ResolveCheckout(ctx, directory)
	if err != nil {
		return err
	}
	repository := repo{root: identity.Directory}
	lock, err := worktrees.New(identity.Directory).LockCheckoutMutation()
	if err != nil {
		return err
	}
	defer lock.Close()
	tips := map[string]string{}
	var failures []error
	for _, candidate := range candidates {
		if candidate.Repository != identity.Upstream {
			return fmt.Errorf("checkout does not match repository %s", candidate.Repository)
		}
		tip, fetched := tips[candidate.Target]
		if !fetched {
			tip, err = repository.fetchBranch(ctx, "origin", candidate.Target)
			if err != nil {
				failures = append(failures, err)
			}
			tips[candidate.Target] = tip
		}
		if tip != "" && repository.isAncestor(ctx, candidate.Commit, tip) {
			if err := client.RecordExternalIntegration(ctx, project, candidate, tip); err != nil {
				failures = append(failures, err)
			}
		}
	}
	return errors.Join(failures...)
}
