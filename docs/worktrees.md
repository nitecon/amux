# Task worktrees

The [worktrees package](../worktrees/worktrees.go) owns the Git worktree
lifecycle. Call `worktrees.New(checkoutDirectory)` to provision, inspect,
lock, or clean up worktrees for that checkout. The worker runtime schedules
cleanup on startup, on gateway broadcasts, on its timer, and around task execution.

Status: Release A implementation is complete. Task worktree provisioning,
managed-worktree startup guidance, and cleanup are implemented. The configured
client reconciles on startup, after gateway change broadcasts and reconnects,
and every five minutes, including while idle. Worker runs reconcile before and
after execution. A task worktree lives only while an agent runs in it. When the
agent stops, Amux commits pending changes as "Stop hook on <commit>", pushes the
task branch to origin and removes the worktree and the local branch; the next
agent, on any machine, gets a new worktree from that branch. Once a task is done
and its work is on the default branch, its branch is deleted on origin too. A
worktree Amux cannot save is kept and retried. This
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
existing work-submission branch prefix (`amux/` by default).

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
coordination task can complete without a code submission. A cross-project
delegation sender inspects the receiving task’s outcome.

A review is its own task. Its branch and worktree start from the submitted
commit of the task under review, so the reviewer checks committed work only.
Above the worktree size limit, reviewers inspect the submitted SHA directly
from the main repository, even after its default branch advances.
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
checkout. Amux reserves that directory for one agent at a time and starts the
agent with the existing files and HEAD. When a project crosses the limit,
previously bound tasks also start in the main repository. Their previous
branches and worktrees remain available for inspecting earlier work.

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

- The agent commits and pushes its own work and then calls `complete_work`
  with the pushed commit hash.
- A reviewer inspects the recorded completed commit. Uncommitted changes in
  the author's checkout are never part of the review.
- Ignored and untracked files, including build output, do not travel. A fresh
  worktree needs its own build.
- Forced reassignment preserves unpublished work. In a managed worktree, a
  clean successor starts from the last published commit. A dirty or divergent
  worktree blocks until the old writer stops and an operator reconciles and
  publishes the recovered work to the bound task branch. The waiting worker
  then retries. Above the size limit, the successor reserves the main repository
  as it stands, including its current HEAD and local changes.
- Timed forced handoffs do not pin a commit. A voluntary handoff pins its
  verified commit. A managed worktree blocks if its branch has since advanced.
  In a large repository, the successor fetches origin and inspects the recorded commit. See
  [delegation and recovery](goals/tasks.md#delegation-and-recovery).

One agent writes in a checkout at a time. When worktrees are enabled, the
author, each subtask, and the reviewer each work in their own worktree.

## Finishing a task

The agent that did the work finishes it. It commits without attribution lines,
fetches the project's default branch, brings its commit onto the latest tip and
pushes without force. Where the project has CI the machine can see, it first calls
`task_ci_wait` with the task `id` and integer `minutes` (0–60), then blocks on
the run, for example `gh run watch <run-id> --exit-status`, waits for a green
run on the pushed commit and fixes any failure; otherwise it runs
the project's tests. It then calls `complete_work` with the full commit hash.

The task stays In Progress until that call and then moves to Done. The gateway
records the commit in a `Work completed: <hash>` comment. A large repository
has no task branch: its commits are already on the default branch. If branch
protection prevents a direct push, the agent settles it with the project's
agents and asks a task question only as a last resort.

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

Automatic host reconciliation retires every managed worktree no agent is using:
it saves the work to the task branch on origin as described above and removes
the worktree. The five-minute pass also deletes origin branches of done tasks
whose tip is on the default branch, wherever they were created. An unfinished merge, rebase,
cherry-pick or revert is aborted first, and the work before it is saved. Work
that diverged from origin's task branch is pushed to a second branch named
after the task branch and the commit. Local task branches whose commit origin
already holds are deleted. A worktree that still cannot be saved is kept, named
in the client log and retried; cleanup never opens
a question on a task. Execution and Git locks are temporary: retry on a later
pass.

When Amux cannot bring a task worktree to the state it expects, the agent still
starts: an existing worktree is used as it is, a missing one is created from the
task branch or the default branch, and the agent's startup guidance names what
Amux found so the agent resolves it as part of the task.

Use the same local checkout lock for startup and cleanup. Immediately before
removal, recheck the task's completion conditions, execution leases, Git
status, and recoverability of the exact commit. Keep unfamiliar worktrees,
untracked user files, and in-progress Git operations for review. The maintenance hook
leaves every branch alone that still holds work missing from the default branch.

When launching an agent in a task worktree, include this instruction in its
startup guidance: “You are already in this task’s worktree. Work in this
checkout and use its existing task branch. Do not create another worktree.”

## Validate before building

- **Checkout identity.** The checkout ID includes the canonical directory
  ([identity.go](../identity/project/project.go)), so a worktree is a separate
  checkout from the main one. Confirm that an agent launched in a worktree can
  register, claim, and complete a task.
- **Branch upstream.** Confirm that an agent can push its commit to the default
  branch from a worktree.
- **Protected default branches.** When branch protection rejects a direct push,
  the agent keeps the task In Progress and settles it with the project agents
  before asking the user.
- **Windows path length.** Test the full UUID path under the configured root.
  If it cannot be created, surface a checkout block and allow a shorter durable
  root. Preserve the task and branch UUID.

## Agreed decisions

- **Size and scheduling.** The default limit is 500 MB and can be configured.
  Measure the bare or shared Git directory including Git LFS. Exclude builds
  and ignored checkout files. Above the limit, Amux disables worktrees and
  leaves the task queued until an eligible agent can reserve the main
  checkout. No agent creates a worktree, branch, or pull request in
  that repository. Waiting for a checkout does not count toward inactivity
  reassignment.
- **Branch origins.** A top-level task branches from the default branch. A
  subtask uses its recorded base according to the parent’s integration state.
  When worktrees are enabled, a review gets its own worktree at the completed commit.
- **Handoff and cleanup.** Same-project delegation requires a verified published
  commit. A dirty or divergent managed worktree blocks forced reassignment.
  A clean successor worktree starts from the last published commit. Above the
  size limit, the successor reserves the main repository as it stands.
  The successor preloads the existing
  server conversation before execution. When a task and its subtasks close,
  Amux removes their worktrees on every machine with the project, and a
  reconciliation loop catches any that were missed.

- **Finishing.** The agent that did the work commits it, brings it onto the
  latest default branch, pushes it and calls `complete_work` with the commit
  hash. The task stays In Progress until then and moves straight to Done.
- **Blocked checkout.** The assigned agent asks a task question if it cannot
  continue. The task, branch, and conversation retain their existing identities
  and project binding.
