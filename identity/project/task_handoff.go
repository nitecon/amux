package project

import (
	"context"
	"fmt"
	"strings"
)

// PublishedTaskCommit verifies a clean bound checkout against the remote tip.
// It reads the remote without creating refs or moving the checkout.
func PublishedTaskCommit(ctx context.Context, directory, repository, remote, branch string) (string, error) {
	checkout, err := ResolveCheckout(ctx, directory)
	if err != nil {
		return "", err
	}
	if checkout.Upstream != repository || remote != "origin" {
		return "", fmt.Errorf("the selected checkout does not match the task repository")
	}
	if err := ValidatePushRepository(ctx, checkout.Directory, repository); err != nil {
		return "", err
	}
	if err := ValidateTaskBranch(ctx, checkout.Directory, branch); err != nil {
		return "", err
	}
	operation, err := LockCheckoutMutation(checkout.Directory)
	if err != nil {
		return "", err
	}
	defer operation.Close()
	head, err := validateTaskCheckout(ctx, checkout.Directory, checkout.Directory, branch, true)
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
