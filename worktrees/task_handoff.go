package worktrees

import (
	"context"
	"fmt"
	"strings"

	projectid "github.com/nitecon/amux/identity/project"
)

// PublishedTaskCommit verifies a clean bound checkout against the remote tip.
// It reads the remote without creating refs or moving the checkout.
func (w *Worktrees) PublishedTaskCommit(ctx context.Context, repository, remote, branch string) (string, error) {
	checkout, err := projectid.ResolveCheckout(ctx, w.directory)
	if err != nil {
		return "", err
	}
	if checkout.Upstream != repository || remote != "origin" {
		return "", fmt.Errorf("the selected checkout does not match the task repository")
	}
	resolved := New(checkout.Directory)
	if err := resolved.ValidatePushRepository(ctx, repository); err != nil {
		return "", err
	}
	if err := resolved.ValidateTaskBranch(ctx, branch); err != nil {
		return "", err
	}
	operation, err := resolved.LockCheckoutMutation()
	if err != nil {
		return "", err
	}
	defer operation.Close()
	head, _, err := validateTaskCheckout(ctx, checkout.Directory, checkout.Directory, branch, true, false, nil)
	if err != nil {
		return "", fmt.Errorf("prepare the checkout before handing off: %w", err)
	}
	ref := "refs/heads/" + branch
	value, err := gitValue(ctx, checkout.Directory, "ls-remote", "--refs", remote, ref)
	if err != nil {
		return "", fmt.Errorf("cannot verify published branch %q: %w", branch, err)
	}
	commit, observed, ok := strings.Cut(value, "\t")
	if !ok || observed != ref || !validCommit(commit) || commit != head {
		return "", fmt.Errorf("push the current commit %s to %s/%s before handing off", head, remote, branch)
	}
	return head, nil
}
