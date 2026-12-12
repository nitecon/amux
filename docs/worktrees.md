# Task worktrees

The [worktrees package](../worktrees/worktrees.go) owns the Git worktree
lifecycle. Call `worktrees.New(checkoutDirectory)` to provision, inspect,
lock, or clean up worktrees for that checkout. The worker runtime schedules
cleanup on startup, on gateway broadcasts, on its timer, and around task execution.

Status: Release A implementation is complete. Task worktree provisioning,
managed-worktree startup guidance, and cleanup are implemented. The configured
client reconciles on startup, after gateway change broadcasts and reconnects,
and every five minutes, including while idle. Worker runs reconcile before and
after execution. It removes closed-task worktrees whose exact HEAD is still
recoverable from the live remote branch, and asks the current task owner about
retained candidates at twice the configured local pool slots. Open tasks,
including User review, and parents with open descendants retain their worktrees
regardless of that limit. Completion cleanup also retires a task branch after the
source task is done, its merged commit is verified on the live target, and its
descendants are closed; deletion is guarded against a moved remote tip. This
document records the contract for Release A of the
[task continuity milestones](goals/tasks.md#milestones). The design-time code
baseline is listed under [historical foundations](goals/tasks.md#historical-foundations).
The [agreed decisions](#agreed-decisions) summarize the worktree contract.

## Goal

Agents work on a task in a folder that belongs to that task. The same task can
continue on another machine, or in the same folder on one machine, without
depending on what a previous agent left on disk.

- Task `abc-123` is worked on branch `amux/abc-123` in worktree `abc-123`.
- A subtask has its own branch and worktree. Its starting point depends on
  whether the parent is still developing or has already integrated its work.
- A review has its own worktree, created from the submitted commit.
- If the folder is missing (another machine, or it was cleaned up), amux checks
  it out again from the pushed branch.

The branch travels between machines. The worktree is a local checkout of it
that any machine can recreate.

## Task branch

Each task with a worktree has one branch, `<prefix><full task UUID>`, using the
existing work-submission branch prefix (`amux/` by default). This is the name
pull-request mode already pushes to; see
[Submitting work](gateway-cli.md#submitting-work).

The [task continuity target](goals/tasks.md#target-state) pairs that branch
with the task's primary conversation using the same UUID. Same-project
delegation keeps the branch when ownership moves to another machine or OS.
The sender confirms that its changes are committed and pushed, and tooling
verifies the remote branch commit before transferring ownership. The receiving
agent opens its own worktree for that commit on the existing branch. In the
[staged handoff in v0.12.2](goals/tasks.md#staged-voluntary-handoff-in-v0122),
confirmation saves the request locally. The worker checks the clean checkout
and remote branch again after draining the current turn, before transferring
ownership. Forced handoff uses published Git without waiting on the sender.
It does not authorize deleting local work. A dirty or divergent receiving
checkout blocks execution until its unpublished work is reconciled.
Record the repository identity, remote, branch, and prefix when the branch is
first published. Confirm that the receiving checkout belongs to the same
repository and can fetch the recorded commit.

The checkout binding records the base branch, required commit when applicable,
and integration target. Checkout, submission, and reassignment use that decision.
A child of an active coding parent waits for the parent to publish its branch,
then starts from that branch and merges back into it. For a follow-up to
completed work, fetch the surviving integration target and verify it contains
the required parent commit. Start the follow-up from the fetched tip. A
coordination task can complete without a code submission. A child of a
completed non-software parent with no submission has no required commit and
starts from the parent's recorded integration target, or the default branch
when none is recorded. A cross-project delegation sender inspects the receiving
task’s outcome; a delegated tracker ready for that completion inspection starts
without provisioning a checkout and clears any earlier checkout block.

A review is its own task. Its branch and worktree start from the submitted
commit of the task under review, so the reviewer checks committed work only.
In a repository above the worktree size limit, an exact-revision review can
use the shared default checkout only while its tip matches the submitted SHA.
If the tip has advanced, the worker reports the required SHA and preserves
the shared checkout.
When the author pushes changes in response to the review, the review branch
fast-forwards to the new submitted commit.

## Worktree location

amux uses the first available root:

1. `<projects_directory>/.amux/worktrees`, when the client has a projects
   directory configured.
2. `~/.amux/worktrees`.

The worktree is `<root>/<project>/<task UUID>`. Checkout discovery reads only
the direct children of the projects directory, so these folders are not listed
as project checkouts.

Report checkout as blocked if a durable root cannot be used. Preserve paths
with unpublished changes across application restarts.

## Size limit

Worktrees are used only when the repository is at most 500 MB. The limit is
configurable.

Measure the bare Git data. For a normal checkout, use the repository's `.git`
directory. For a linked worktree, resolve the shared Git directory. Include
stored Git LFS data, including an external LFS storage directory when configured,
and count it once. Builds and ignored files in the working checkout are outside
this measurement.

A larger repository stays on its default branch on every machine. It has no
task branches. No agent may create a worktree, a branch, or a pull request
there. Agents commit and push to the default branch from the existing project
checkout. Leave the task queued until an eligible agent has an available
existing checkout on the default branch. Keep one writer at a time in a shared
checkout. On assignment, tell the agent to use the existing checkout and stay
on the default branch. Waiting for an eligible checkout does not count as agent
inactivity.

## Ensuring a worktree

Amux runs these checks before starting an author or reviewer on a task that
uses a worktree. Large repositories use the assigned existing checkout.

1. **The folder exists.** Fetch the task branch and fast-forward. If the folder
   has uncommitted changes or has diverged from the remote branch, stop and
   report on the task. Preserve unpublished work, including after forced
   reassignment; never reset or discard it.
2. **The folder is missing and the branch is on the remote.** Fetch the branch
   and add the worktree from it.
3. **Neither exists on first checkout.** Create the branch, add the worktree,
   and push the branch with its upstream set. A top-level task starts from the
   fetched remote default branch. A child uses its recorded base and a review
   starts at the exact submitted commit. For a previously published task, report a missing
   branch or commit as blocked.

amux then starts the agent with the worktree as its checkout.

Before creating a worktree, Amux records a bounded creation intent under the
checkout lease and asks Git to lock the new worktree with a unique reason. A
retry can finish setup only when the intent, Git lock, repository, path,
branch and expected commit agree and the checkout is clean. Unmarked
worktrees without that evidence remain outside Amux's ownership. A crash
before Git has created complete worktree metadata, or a changed base before an
unmarked checkout is recovered, remains blocked for inspection. Amux does not
delete or reset the partial checkout to recover it.

## Pushed work only

Only pushed commits reach another machine. Handoff therefore means pushed:

- The native MCP `submit_work` tool in a bound task conversation commits the
  listed paths and publishes them to the task branch. There is no public
  standalone submit-work CLI.
- Before submitting, a task branch may be fast-forwarded to its current
  integration target (normally `origin/main`) so gates run on that base.
  `submit_work` verifies both published tips and rejects unrelated local
  commits or a concurrent change to the task branch. It commits the listed
  paths and publishes the fast-forward without rebasing the verified tree.
- A reviewer reviews the recorded submitted commit in the review's own
  worktree. Uncommitted changes in the author's worktree are never part of the
  review.
- Ignored and untracked files, including build output, do not travel. A fresh
  worktree needs its own build.
- Forced reassignment preserves unpublished work in existing checkouts. A
  clean successor checkout starts from the last published commit; dirty or
  divergent checkouts block. Once the old writer has stopped, an operator can
  reconcile and publish the recovered work to the bound task branch; the
  waiting worker retries. Timed forced handoffs do not pin a commit. A voluntary
  handoff pins its verified commit and blocks if the branch has since advanced. See
  [delegation and recovery](goals/tasks.md#delegation-and-recovery).

One agent writes in a task folder at a time. The author, each subtask, and the
reviewer each work in their own worktree.

## Merge on completion

Amux starts the merge when completion is requested. It records the verified
merge before marking the task done.

With submission review enabled, that point is the reviewer's approval: today an
`approved` verdict moves the source task to done, and `changes_requested`
returns it to the queue for its author. Without review, it is the ordinary Done
transition.

The last agent to commit and push the task changes owns the merge and runs it
in the task worktree. The merge is assigned work. If that agent is unavailable
or inactive, the usual [nudge path](goals/tasks.md#delegation-and-recovery)
applies and the merge is delegated to another eligible agent. Each task merges
into its recorded integration target. For active parent work this is the parent branch. For a follow-up it is the surviving target.
A large repository has no task branch to merge: its commits are already on the
default branch, and completion verifies the pushed commit. If branch protection
prevents a direct push, ask a task question and keep the task blocked.

1. Fetch and integrate the latest recorded target branch. Evaluate the combined result,
   resolve conflicts, and confirm the task changes still work with upstream.
2. Push the result without force, or use the required pull-request flow. If the
   target branch moves, integrate the new upstream before pushing again.
3. Record the merged commit SHA. Assign a separate evaluation of the merged
   result to an independent agent. That agent checks that the combined result
   serves both sets of work and fixes, commits, and pushes any failure under
   its current task. Keep the task pending until the merge and evaluation pass.

A changed default branch does not reopen review of the existing submission.
The independent evaluation checks the integrated result. Approval remains tied
to the submitted task commit. Ask a task question if a checkout, conflict, or
required check blocks progress.

Git and SQLite commit separately. If the push succeeds and recording fails,
reconcile from the observed remote commit before retrying the state write.

## Cleanup

Amux marks worktrees it creates and names their paths and branches from the
task UUID. Reassignment stops the old native worker but currently does not
remove its worktree. Worktrees created outside Amux remain outside the managed
cleanup scope.

When a task and all its subtasks close, Amux removes their worktrees, including
review worktrees, on every configured client that has the project. The gateway's
authenticated change stream wakes cleanup on every connected client; startup,
reconnect and five-minute reconciliation also cover machines that were offline
at close. Cleanup runs without an agent or active pool slot.
Remove a worktree only when it is no longer in use. Check that it
has no uncommitted changes and that its commits are recoverable from a remote
branch or the merged result. Retire the task branch only after a successful
merge. Keep and report any worktree that still contains local-only work.

Automatic host reconciliation counts Amux-managed worktrees on the machine
against the number of configured local agent slots, including idle slots. At
two or more worktrees per slot, clean up closed-task worktrees whose changes are
committed and recoverable remotely. For worktrees that need a decision, ask a
cleanup question identifying their tasks, paths, and unpublished changes. With
zero configured slots, completion cleanup still applies. Open tasks, User review
tasks and parents with open descendants are preserved even under disk pressure.
Execution and Git locks are temporary: retain the worktree and retry on a later
pass without opening a user question on another task.

Use the same local checkout lock for startup and cleanup. Immediately before
removal, recheck the task's completion conditions, execution leases, Git
status, and recoverability of the exact commit. Keep unfamiliar worktrees,
untracked user files, and in-progress Git operations for review. Deduplicate
cleanup questions for an unchanged candidate set. The maintenance hook
removes local worktrees only. Before retiring a remote branch, the gateway
checks open descendants and checkout, review, and integration dependencies. It coordinates retirement
with new attachments. Git deletes only the expected remote tip. A worker
that restarts after Git succeeds reconciles the missing ref with the recorded
retirement before allowing new attachments.

When launching an agent in a task worktree, include this instruction in its
startup guidance: “You are already in this task’s worktree. Work in this
checkout and use its existing task branch. Do not create another worktree.”

## Validate before building

- **Checkout identity.** The checkout ID includes the canonical directory
  ([identity.go](../identity/project/project.go)), so a worktree is a separate
  checkout from the main one. Confirm that an agent launched in a worktree can
  register, claim, submit, and complete a task.
- **Branch upstream.** Confirm that commit-and-push mode pushes to the task
  branch from a worktree without changes.
- **Protected default branches.** Verify how the pull-request flow reports
  completion and identifies the merged submission. Keep the task pending until
  the merge is verified.
- **Windows path length.** Test the full UUID path under the configured root.
  If it cannot be created, surface a checkout block and allow a shorter durable
  root. Preserve the task and branch UUID.

## Agreed decisions

- **Size and scheduling.** The default limit is 500 MB and can be configured.
  Measure the bare or shared Git directory including Git LFS. Exclude builds
  and ignored checkout files. Above the limit, Amux disables worktrees and
  leaves the task queued until an eligible agent has an available checkout on
  the default branch. No agent creates a worktree, branch, or pull request in
  that repository. Waiting for a checkout does not count toward inactivity
  reassignment.
- **Branch origins.** A top-level task branches from the default branch. A
  subtask uses its recorded base according to the parent’s integration state.
  A review gets its own worktree at the submitted commit.
- **Handoff and cleanup.** Same-project delegation requires a verified published
  commit. Forced reassignment preserves unpublished local work and blocks a
  dirty or divergent checkout. A clean successor starts from the last published
  commit. The successor preloads the existing
  server conversation before execution. When a task and its subtasks close,
  Amux removes their worktrees on every machine with the project, and a
  reconciliation loop catches any that were missed. The maintenance hook
  evaluates cleanup at twice the configured local slot count.

- **Merge ownership and evaluation.** The last agent to commit and push
  integrates upstream and verifies its changes. An independent agent evaluates
  the merged result and fixes, commits, and pushes failures under its current
  task. A newer default branch does not trigger another review of existing code.
  If the merge owner is unavailable, the merge follows the same nudge and
  delegation path as any other work.
- **Blocked checkout.** The worker records the checkout block and retries.
  Waiting for a parent to publish, missing or unverifiable checkout evidence,
  and retryable gateway errors do not ask a task question. Other failures, such
  as a dirty or divergent checkout or a Git fetch failure, ask one task question
  per distinct reason. The task, branch, and conversation retain their existing identities
  and project binding.
