package worktrees

import "time"

// SetWorktreeTimeoutForTest shortens the per-worktree reconcile budget.
func SetWorktreeTimeoutForTest(timeout time.Duration) func() {
	previous := worktreeTimeout
	worktreeTimeout = timeout
	return func() { worktreeTimeout = previous }
}
