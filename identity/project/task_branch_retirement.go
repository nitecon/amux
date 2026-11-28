package project

import (
	"context"
	"errors"
	"fmt"
)

var ErrTaskBranchMoved = errors.New("task branch moved after the recorded integration")

// DeleteTaskRemoteBranch retires the approved branch tip. The caller verifies
// task completion, descendant state and remote merge evidence under the
// checkout locks before requesting deletion.
func DeleteTaskRemoteBranch(ctx context.Context, directory, branch, expectedCommit string) error {
	if err := ValidateTaskBranch(ctx, directory, branch); err != nil {
		return err
	}
	if !validCommit(expectedCommit) {
		return fmt.Errorf("branch retirement requires the approved commit")
	}
	defaultBranch, err := RemoteDefaultBranch(ctx, directory)
	if err != nil {
		return err
	}
	if branch == defaultBranch {
		return fmt.Errorf("the default branch cannot be retired")
	}
	tip, err := remoteBranchTip(ctx, directory, branch)
	if err != nil || tip == "" {
		return err
	}
	if tip != expectedCommit {
		return fmt.Errorf("%w: %s", ErrTaskBranchMoved, branch)
	}
	ref := "refs/heads/" + branch
	if _, err := gitValue(ctx, directory, "push", "--force-with-lease="+ref+":"+expectedCommit, "--", "origin", ":"+ref); err != nil {
		latest, inspectErr := remoteBranchTip(ctx, directory, branch)
		if inspectErr == nil {
			switch {
			case latest == "":
				return nil
			case latest != expectedCommit:
				return fmt.Errorf("%w: %s", ErrTaskBranchMoved, branch)
			}
		}
		return fmt.Errorf("retire task branch %s: %w", branch, err)
	}
	return nil
}
