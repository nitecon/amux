# Task continuity and agent handoff

## Target state

One task represents one outcome across machines and providers. A task and its
primary conversation are separate records with the same UUID. In a repository
that uses worktrees, the canonical branch is `<prefix><full task UUID>`, with
`amux/` as the default prefix. Branch, worktree, task links, and conversation
links all point to the same work. A [large repository](#delegation-and-recovery)
has no task branches and works on its default branch. A task's UUID and project
are immutable. The primary conversation is permanently bound to that task and
project. Cross-project delegation creates a separate target task and UUID in the
destination project.

An agent is one worker slot for one provider in one project on one enrolled
machine. The server issues and stores a durable agent UUID and display name for
each combination of machine, project, provider, and slot. Two slots for the same
provider on the same machine are two agents with different UUIDs and names. A
new slot is a new agent, and each agent can have its own model and effort
settings. This identity survives client reinstalls and worker restarts that
retain the machine's enrollment identity. Execution sessions, instances, and
provider thread IDs identify the exact execution. Record the agent UUID and
display name on each authored message or action, alongside the execution
identity used for fencing. Preserve attribution on existing entries when
ownership or an agent name changes.

Agents and conversations are separate records. An agent session runs in one of
two conversations: the agent's own conversation, keyed by its agent UUID, or a
task conversation, keyed by the task UUID. Several agents can take part in the
same task conversation over time, one at a time. Delegation removes the current
agent and adds the next one, which is why task conversations and task worktrees
move together.

An authorized client opens or resumes an agent's own conversation by the agent
UUID. For example, start a conversation with a Linux agent, then open it from
an enrolled MacBook and continue with the same transcript and Linux-hosted
agent. Each agent has exactly one own conversation, bound to the agent's
project. Enforce project access when resolving it. Reopening from another
device continues the current conversation. When the user starts a new session,
fence the old session, truncate the conversation thread under the same agent
UUID, and send the initial instructions again as for any new session. The
truncated entries are not archived. Reconnect and task reassignment resume the
existing transcript.

The server owns the conversation transcript. Each task has its own conversation
keyed by the task UUID. The application never merges conversations. The Amux
client keeps an in-memory view and sends a WebSocket append for every agent entry, including
text and tool calls. Each append has a stable request ID. The server validates
the writer, commits the entry, and acknowledges it with its sequence. The
client validates sequence continuity and fills gaps from the server. Reconnect
retries use the same request ID to avoid duplicate entries. Continuation and
export read the authoritative transcript without a local conversation file.

Build only for this target state. The application carries no compatibility
paths for the old conversation, agent, or project formats. After the upgrade
it reads only the new format. The operator authorized discarding the
pre-v0.12 transcripts. No physical deletion was performed. These transcripts
are not visible in Release B. A clean install with no prior Amux data also
starts with empty history.

A separate, one-time migration script can convert the old records. Running it
is an optional product capability for deployments that choose to migrate
history; rehearsals may use disposable copies. The operator authorized
discarding pre-v0.12 history for the current fleet. No identity mapping,
pending-result reconciliation, import receipt, or maintenance window is a
rollout gate. No physical deletion was performed. When used, the script merges a task's
several past-owner conversations, in order, into the single task conversation
keyed by the task UUID. This is the only place conversations are merged.

Credentials are outside this goal. Each project decides how its agents obtain
credentials, including any OpenBao or SSH provisioning it operates. Amux
provides the distinct agent UUID, which a project may use to bind an agent to a
credential. Import and handoff do not provision or transfer credentials.

## Historical foundations

The source links in this table point to the commit before Release A. The
execution order below describes the upgrade gates for both releases.

| Area | Design-time baseline | Change needed |
| --- | --- | --- |
| Server transcript | `amux_conversations` and `amux_conversation_events` in [conversations.go](https://github.com/nitecon/amux/blob/4e613afc616d57b3df0a76da15b50889877d99e4/storage/conversations.go) store events with a per-conversation sequence and a unique event ID. A conversation has its own ID and an optional task ID, and a task can have several conversations, one per owner execution. | Key the task conversation by the task UUID and make the owner a changeable field. The storage and deduplication are already in place. |
| Agent's own conversation | `amux_fleet_conversations` in [fleet_conversations.go](https://github.com/nitecon/amux/blob/4e613afc616d57b3df0a76da15b50889877d99e4/storage/fleet_conversations.go) holds one conversation per project and worker session, with the hostname. | Key it by the server-issued agent UUID. |
| Agent identity | [agent.go](https://github.com/nitecon/amux/blob/4e613afc616d57b3df0a76da15b50889877d99e4/identity/agent/agent.go) derives the display name on the client by hashing the worker session ID. `Origin` carries session, instance, provider, and OS. | The server issues the agent UUID and name per machine, project, provider, and slot. `Origin` stays as the execution fence. |
| Fencing | [conversation_fence.go](https://github.com/nitecon/amux/blob/4e613afc616d57b3df0a76da15b50889877d99e4/storage/conversation_fence.go) binds task mutations to the current conversation owner. `task_revoked_conversations` blocks a revoked execution. | Reuse for the handoff. Fence by the owner execution on the single task conversation. |
| Ownership transfer | `ReassignTask` in [task_reassignment.go](https://github.com/nitecon/amux/blob/4e613afc616d57b3df0a76da15b50889877d99e4/storage/task_reassignment.go) transfers an active task from its exact owner. [task_delegations.go](https://github.com/nitecon/amux/blob/4e613afc616d57b3df0a76da15b50889877d99e4/storage/task_delegations.go) implements cross-project delegation. | Add the published-commit check and conversation ownership to the same-project transfer. Cross-project delegation is unchanged. |
| Inactivity | The reclaim controller ([reclaim.go](https://github.com/nitecon/amux/blob/4e613afc616d57b3df0a76da15b50889877d99e4/controllers/reclaim.go), [task_progress.go](https://github.com/nitecon/amux/blob/4e613afc616d57b3df0a76da15b50889877d99e4/storage/task_progress.go)) pings after 5 and 10 quiet minutes and requeues at 15. It counts events from the exact execution and pauses while the task waits on the user. | Preserve two pings and reassignment at 15 minutes. Pause for checkout blocks. The reminder plugin in [router_reminder.go](https://github.com/nitecon/amux/blob/4e613afc616d57b3df0a76da15b50889877d99e4/storage/router_reminder.go) is separate and stays as it is. |
| Task branch and submission | `branchName` in [worksubmission.go](https://github.com/nitecon/amux/blob/4e613afc616d57b3df0a76da15b50889877d99e4/worksubmission/worksubmission.go) already produces `<prefix><task UUID>`. Commit-and-push mode pushes to the upstream of the current branch. | No naming change. In a task worktree the upstream is the task branch. |
| Checkouts | [worktree.go](https://github.com/nitecon/amux/blob/4e613afc616d57b3df0a76da15b50889877d99e4/identity/project/worktree.go) only reads checkout status. Clone locking exists under [identity/project](https://github.com/nitecon/amux/tree/4e613afc616d57b3df0a76da15b50889877d99e4/identity/project). [machine_checkouts.go](https://github.com/nitecon/amux/blob/4e613afc616d57b3df0a76da15b50889877d99e4/storage/machine_checkouts.go) records each host's reported checkouts as display metadata. | Worktree creation, the checkout lock for launch, submission, and cleanup, and the size measurement are new. |
| Review | [submission_review.go](https://github.com/nitecon/amux/blob/4e613afc616d57b3df0a76da15b50889877d99e4/storage/submission_review.go) applies a review verdict to the source task. A review is its own task. | Give the review its own worktree at the submitted commit. Start the merge on approval. |
| Startup guidance | [guidance.go](https://github.com/nitecon/amux/blob/4e613afc616d57b3df0a76da15b50889877d99e4/startupguidance/guidance.go) builds the startup context. | Add the worktree and large-repository instructions. |
| Local transcripts | Previous clients wrote task and fleet transcripts to local files. | Remove once the server transcript is authoritative. |

## Execution order and release status

Use this file as the release checklist. Release A (milestones 1 and 2) is
implemented and committed. Its matching desktop and headless clients must be
staged together and its gates verified before Release B is upgraded. See the
[worktree contract](../worktrees.md), [deployment guide](../../deploy/README.md),
and [update guide](../updates.md) for operator steps. A packaged build passing
CI or local packaging checks is not evidence that the release has been
deployed and verified on staging or production.

For Release B, identity and the new transcript schema are milestones 4 and 5.
The separate, versioned `migrate-v0.12.0` importer remains an optional product
capability for deployments that choose to migrate history. The operator
authorized discarding the pre-v0.12 transcripts for this fleet. No physical
deletion was performed, and the transcripts are not available in Release B.
No archive mapping, pending command result, import receipt, or import
maintenance window gates the fleet rollout. Importer rehearsals use disposable
copies. Then complete ownership transfer in
milestone 6, timed recovery in milestone 7, and rehearse rollback and cutover
in milestone 8. Each milestone's completion criteria apply to the normal
client and server entry points. Deployment readiness means the matching
server/client build has also passed a staging upgrade and recovery rehearsal;
production deployment remains a separate operator action.

Use these gates when running the plan:

| Gate | Evidence required to proceed |
| --- | --- |
| Release A deployment | Package the same commit for Linux, macOS, and Windows. Deploy the matching gateway and clients, then verify a task checkout, submission, merge evaluation, and cleanup on that deployment. Follow the [worktree rollout](../../deploy/README.md#release-a-task-worktrees). |
| Optional importer rehearsal | On disposable copies only, exercise the versioned importer and clean-install paths. Verify identity mapping, dry run, apply, receipt, attribution, and rollback for product support. This is not a prerequisite for this fleet rollout. |
| Release B rollout | Deploy the packaged Release B build and verify normal service and handoff behavior. No pre-v0.12 history mapping, pending-result reconciliation, importer receipt, or import maintenance window is required. The operator authorized discarding these transcripts; no physical deletion was performed. |
| Release B promotion | Record the candidate commit, platform checks, staging host roles, and results of both cross-host scenarios in milestone 8. Publish packages using the [release procedure](../updates.md#release-packages). Record the deployed gateway and client versions and post-deployment observations separately from package publication. |

### Historical release gate evidence (2026-11-28)

This records the gate state before the later operator waiver and fleet rollout.
Import receipt, mapping, and migration observations below are historical
evidence, not current fleet rollout gates.

- Release A candidate `bc3bfd7` passed a Linux Docker rehearsal with the
  packaged gateway, three headless clients, a scripted provider, loopback
  bearer authentication, and a local bare Git remote. One worker submitted
  from its assigned worktree, a second approved the submitted commit, and a
  third evaluated the integrated commit. After all children closed, restarting
  the workers removed all managed worktrees and retired the merged source
  branch. The submitted change remained on the default branch.
- Commit `6f24877` passed a macOS-to-Linux Docker WebSocket continuation
  rehearsal with separately enrolled certificates and the same agent UUID at
  generation 1. After reconnecting from sequence 5, the client received a
  second response from the scripted provider. The export grew from six to
  eleven records and preserved the original six byte-for-byte.
- Tagged Release A `v0.11.0` packages passed macOS and Windows verification.
  The `v0.12.0` importer passed dry run, apply, and retry on a disposable
  database and archive. A retained post-verification profile copy contains
  the receipt for 2 sources, 2 destinations, and 3 events. Matched pre-B and
  post-rollback fixture databases both pass SQLite `quick_check`, each retain
  2 legacy conversations, and neither contains a v0.12 receipt. Native macOS
  and Linux update logs verify restoration of the original v0.11.0 packages.
- Stable Release B `v0.12.0` was tagged at `b90ba32`. A read-only Defcon 2
  audit at that time observed the running Linux binary hash `b8d311ada6580fbcfb234ac76a57a659a01c12dfe9119fc6082d0fd68a93ca73`
  with manifest revision `b90ba32`, but found no importer receipt tables in
  the deployed `application.sqlite`. This was a historical observation before
  the operator authorized discarding pre-v0.12 transcripts for the fleet.
  A live Windows handoff
  is independently verified at sequence 1519: the clean checkout matched
  `ba8bb86a99dd522de2baefbc84eb7540096ca003`, fixture and Linux nonce
  sequences 479 and 482 were preserved with new Windows attribution, and the
  same task/thread UUID continued at generation 1 with a fresh execution and
  native binding. The offline import and rollback rehearsals above verified
  fixture recovery. The operator later authorized discarding pre-v0.12
  transcripts; this historical receipt gap is not a rollout blocker.
- Release B `v0.12.1` is tagged at `8104166` and includes native
  notification isolation. The staged voluntary handoff is in `v0.12.2`,
  tagged at `76d4893`. An isolated v0.12.2 startup advanced schema 48 to 49,
  retained three transcript events and the existing import receipt for two
  sources, two destinations, and three events, and passed SQLite
  `quick_check`. The packaged v0.12.0 binary refused schema 49. Restoring the
  matched schema 48 snapshot let it start with the original counts.
- The v0.12.2 macOS CI package passed deep, strict signature verification
  and reported version 0.12.2. On a second offline fixture, that package
  upgraded the database from schema 48 to 49. The released v0.12.0 importer
  then completed dry run and apply on schema 49 with one fixture archive
  and a worker journal checked to have no pending entries. The import
  verified two distinct sources, two destinations, and three events.
  SQLite `quick_check` passed, and retry detected the committed import
  receipt. This rehearsal used only fixture data.
- GitHub Actions completed packaging for Linux, macOS, and Windows at
  `76d4893`. GitHub published v0.12.2 as the latest stable release. An
  independent check matched all three published archives to the published
  `SHA256SUMS`. The published macOS and Windows archives also matched the
  CI artifacts byte for byte. [CI run](https://github.com/nitecon/amux/actions/runs/46216298485) ·
  [Published assets](https://github.com/nitecon/amux/releases/tag/v0.12.2).
- A matched v0.12.2 rehearsal used the tagged Linux CI package for the
  gateway and worker in Docker, a separately enrolled macOS observer, and
  loopback mTLS. The observer fixture reconnected over WebSocket at
  sequence 4 and received the next turn through sequence 7. Both turns
  retained Linux worker attribution on the same agent and conversation
  UUID at generation 1. The packaged macOS CLI export grew from four to
  seven records and preserved the original four byte for byte. The
  rehearsal used a scripted provider.
- In isolated Linux AMD64 Docker, the published v0.12.0 `amux update`
  discovered and installed the published v0.12.2 release from GitHub. The
  installed files matched the release archive, and all four executables
  reported their expected versions. The gateway and headless client upgraded
  both SQLite databases from schema 48 to 49. Both passed `quick_check`.
  The three transcript events and the import receipt for two sources, two
  destinations, and three events had the same digest before upgrade, after
  upgrade, and after rollback. The worker outbox remained empty. The
  v0.12.0 gateway refused schema 49, then started with the v0.12.0 client
  after restoring the matched binaries and both schema 48 SQLite backups.

### Current production rollout

The operator confirmed that the entire fleet upgraded to v0.12.2 and
authorized discarding the pre-v0.12 transcripts. No physical deletion was
performed. The deployed `amux` project shows
Defcon1 and Defcon2, with Windows-attributed turns verified. No checkout block
or cleanup decision remains. Two obsolete or completed board items were
closed, and the gateway showed zero open tasks, including stale tasks.

Pre-v0.12 history is discarded for import purposes and will not appear in
Release B. No mapping,
pending-result reconciliation, import receipt, or maintenance window gates
the rollout. The importer remains an optional product capability for
deployments that choose to migrate history; its rehearsal is recorded above.
The Defcon2 audit below is retained as
historical evidence, not as an open rollout gate.

### Historical production migration audit

These read-only counts and identity findings describe the historical data
snapshot inspected by the audit. They are not current production counts or
rollout blockers.

The completed read-only Defcon2 audit covered the entire authoritative gateway database
and the identifiable Defcon2 archives and journals. The running Release B
gateway had no `v012_import_complete` or `v012_import_files` table. It retained
448 legacy conversations (443 task-bound and 5 standalone), 275,811 legacy
events, and 236 unsettled legacy commands.

The 443 legacy task conversations mapped to 320 distinct task UUIDs. None
already had a canonical thread in the snapshot. One of the five legacy
standalone conversations resolved to an enrolled agent and had no canonical
thread. Four SQLite standalone conversations and three Defcon2 archive-only
standalone conversations still need verified mappings. Both active Release B
threads were disjoint from the resolved legacy destinations. Their combined
event count rose from 1,771 to 2,041 during the audit, and one had a pending
command.

Defcon2's local archive inventory found 121 Markdown files. Twelve task
archives held 16,856 more entries than the corresponding legacy SQLite logs.
These counts do not establish whether the archives match the gateway sequence.
The active Defcon2 Release A journal had no pending entries. Two historical
backup journals held 3 and 8 entries, whose later delivery was not verified.
The live Release B outbox initially grew from 1,604 to 1,685 events.
Follow-up samples showed the queue drain to 127 and grow again during the
audit's own tool activity. The gateway and worker event cursors advanced
together, the execution matched the canonical owner and generation, and the
logs reviewed had no delivery or generation-fence error. The queue was
still active at the last sample. Other devices' archives and journals were
outside the Defcon2 audit.

On 2026-11-29, after three delivery nudges, the Defcon2 audit task was
force-requeued with operation `8cb6810a-3f3d-5efa-83f4-c9a76ba2e2e5`.
The task returned to `todo` with no owner; the canonical thread retained its
UUID, generation 1, and watermark 1082. No successor is recorded yet, and
rejection of a new append from the former owner has not been verified.

The separate macOS inventory found 151 unique archive UUIDs across five
projects. It covered 145 task-bound archives mapped to 125 distinct task
destinations, plus six standalone archives with 524 records. All six had
distinct native session IDs and no shared event IDs. The two `amux`
Antigravity archives hold distinct histories. Their relationship to any
durable agent or generation remains unverified. Four standalone headers
lack the legacy execution origin. Two matched their conversation UUID,
project, provider, and legacy session to local worker journal entries, but
the archive and saved run instance IDs differ. Neither session matched a
live enrolled target, and the local legacy gateway contained no matching
conversation. No durable destination is proven for any of the six. The
macOS and Defcon2 source inventories have not been deduplicated.

A copy of the macOS Release A worker journal held one pending command
result. The importer refused the dry run with that entry present. Defcon2
found the matching command still `claimed` under a different legacy task
conversation in the live database and two historical backups. The command
was absent from the new handoff conversation. The original macOS journal
and its pending result were retained for reconciliation.

The separate Defcon1 Windows audit found 113 valid, unique Markdown archives
in the `amux` project. A read-only parser checked record framing, decoded
identities, and contiguous sequences. All paths matched their decoded project
and task layout. The audit found no invalid or unreadable archives, duplicate
conversation IDs, or repeated event IDs within an archive. It counted 84,156
events, with 72,517 across 110 task-bound
archives and 11,639 across three standalone archives. Event ID uniqueness
checks followed the importer's per-file validation scope.

All three standalone archives record the original project and provider (two
Codex and one Antigravity). All three lack populated owner session, instance,
provider, and OS fields and have no slot or durable identity fields. The audit
observed the native session field in the header schema. Its value was outside
the audit scope. A read-only follow-up decoded the three standalone
conversation UUIDs from their first archive records and looked up those
exact IDs for `amux` in the known legacy worker-runs table of the current
Windows journal. It found zero matching rows. Exact linkage to a current
enrolled identity remains unverified for all three.
A separate live sample found no Release A outbox entries and 194 Release B
outbox entries in the current Windows journal. Historical Windows journal
backup locations remain unverified.

## Implementation contracts

- Use the enrolled node identity, project, provider, and slot as the server's
  agent lookup key. Treat hostname as display metadata. Resolve opens of an
  agent's own conversation atomically and check authorization against the
  conversation's recorded project on every open. Reject requests to change the
  conversation's project or UUID.
- Treat the branch verification and ownership change as two operations. Verify
  the remote commit using the source checkout, then compare the task revision,
  owner session, execution instance, and verified branch binding at the server
  commit. Repeating the same handoff request returns the same outcome. A changed
  revision requires a fresh check. Check the recorded commit again on the
  receiving host before starting its provider.
- Record checkout blocks, waits for an eligible agent, and execution activity
  separately. Count accepted actions from the current execution, such as a
  message, tool action, or task update. Transport heartbeats and nudge delivery
  do not count as agent activity. Save the latest action and nudge observations
  so a fresh reconciliation pass can evaluate inactivity after restart.
- Reuse the project and execution checks on task writes, conversation output,
  and command claims. Allow one active agent execution per task and conversation.
  Authorized observers may connect without acquiring execution ownership.
  Revoke the old execution and fence it at the server before activating the
  successor. Stale executions cannot publish new output or complete commands
  on the task's behalf. Preserve already recorded
  effects and distinguish interrupted commands from commands safe to run again.
- Keep Git operations on a node with the checkout. Use the stored commit SHA
  to reconcile review, merge, and completion across the Git and SQLite boundary.
  An interrupted completion retries from observed remote state and records the
  result once. Keep completion and cleanup separate so a failed cleanup can be
  retried independently.

## Delegation and recovery

- **Same-project delegation transfers the existing task.** For example, a Linux
  agent can ask a Windows agent to test its changes. The handoff carries the
  required OS and instructions. The Windows agent takes over the same task,
  conversation, and branch, with a fresh execution session. A later return to
  Linux follows the same path. Existing comments, reports, and history stay
  attached to the task.
- **Any agent may delegate work it cannot complete.** The current owner can
  delegate when blocked by capabilities or OS requirements. The handoff carries
  task context and never transfers credentials.
- **The sender confirms the branch is published before delegation.** The
  delegation tool shows the canonical task branch, expected remote, and current
  commit. It prompts the sender to confirm that the task changes are committed
  and pushed. Check that the worktree has no pending task changes and that the
  expected remote branch exposes that commit. If publication cannot be verified,
  keep the current owner and tell the sender what to commit or push. Record the
  verified commit with the handoff so the successor can fetch and check it.
  In a large repository the published commit is on the default branch.
- **Cross-project delegation keeps the linked-task contract.** The source
  tracker and target task retain their own UUIDs and completion rules. Each
  task uses its own UUID for its primary conversation and, where applicable,
  its repository branch. Follow the delegation link to correlate outcomes
  across repositories.
- **Forced delegation uses the same ownership transition.** While work is
  runnable, nudge the current execution after 5 and 10 minutes without an
  accepted action. At 15 minutes, when a third nudge would be due, `fism`
  rechecks the owner and activity and Amux assigns the work to another eligible
  agent. If none is eligible, fence the failed execution and leave the task
  waiting for an eligible worker. This preserves the two-ping policy required
  by task `01a21cd5-5ee7-748d-a32a-af1e9985916e`.
  An accepted action resets the count. Pause
  the countdown during a recorded human-input or checkout block. Forced
  handoff can proceed before sender confirmation or provider turn completion.
  Deduplicate each nudge for the same execution and inactivity window. A restart must not count unsent nudges or send a burst
  to catch up.
- **Forced delegation recovers from published Git.** The successor starts
  from the last published commit. The failed execution’s local changes do not
  transfer, and Amux does not wait for the failed agent to publish.
- **Every assigned step follows the nudge path.** Merging, evaluation, and
  review are assigned work like any other. If the responsible agent is
  unavailable or inactive, the same nudges apply and the step is delegated to
  another eligible agent.
- **Large repositories work on the default branch.** Above the configured
  maximum repository size, which defaults to 500 MB, the repository stays on
  its default branch on every machine. No agent creates a worktree, a branch,
  or a pull request there. Measure the Git data directory and include stored
  Git LFS data. Leave the task queued until an eligible agent has an available
  existing project checkout on the default branch. Assignment guidance tells
  the agent to use that checkout and stay on the default branch.
- **The successor receives the work context before execution starts.** As part
  of checkout, download the existing conversation from the server by task UUID.
  Validate the transcript sequence and preload the transcript, task comments,
  and handoff instructions into the successor's fresh provider session. Apply
  subsequent appends in server order. Preserve pushed commits.
- **A blocked checkout is a work prerequisite.** If the successor cannot fetch
  the recorded commit, surface the missing branch, access issue, or checkout
  conflict as a blocked handoff. Time spent waiting for the branch does not
  count toward the 15-minute inactivity window. The worker records the block
  and retries. Waiting for a parent to publish, missing or unverifiable
  checkout evidence, and retryable gateway errors ask no task question; other
  failures, such as an access issue or checkout conflict, ask one task question
  per distinct reason.

### Staged voluntary handoff in v0.12.2

The sender previews the target and published commit, then confirms from the
managed task execution through MCP or from the sender’s checkout and local
worker journal through the CLI. Confirmation checks the current execution,
task revision, target, clean checkout, and remote branch tip. It records the
intent locally under a stable operation ID. `accepted_pending` confirms the
intent was saved. Ownership changes when the gateway commits the transfer.

The worker lets the current provider turn finish while preventing new prompts
from starting on that execution. It drains the recorded turn output and
command result to the gateway, then rechecks the branch and task revision
before requesting transfer. The gateway commits ownership and the handoff
receipt together. Repeating the same confirmation reports `transferred` once
the worker has recorded gateway acceptance. The successor verifies the
recorded commit and preloads the existing conversation before starting.

If the sender crashes, the next worker start recovers the saved handoff before
rotating the execution or opening a provider. It records a still-started
command as interrupted and drains the surviving journal entries. A temporary
gateway failure leaves the intent and undelivered entries available for retry.
If the gateway committed but its response was lost, the worker can replay the
same operation and recover its recorded receipt. A changed commit or task
revision fails revalidation, so a stale voluntary request cannot transfer
ownership. Forced recovery still follows the inactivity path above.

## Milestones

Deliver in two releases. Release A is milestones 1 and 2: task worktrees,
gates, and cleanup. It has no data migration and settles the items under
[Validate before building](../worktrees.md#validate-before-building) before the
handoff work depends on them. Release B is milestones 3 to 8: identity, the
unified conversation, handoff, and the migration.

### Release A: worktrees

1. **Implement checkout, submission, and merge gates.** Resolve the branch
   binding and use one checkout lock for launch, submission, and cleanup.
   Create worktrees from the base on the task binding and pin review worktrees
   to the submitted commit. Verify the required SHA at checkout and merge.
   Record the integration target for each task following the
   [branch origin rules](../worktrees.md#task-branch). Approval or a Done request
   starts integration. Complete the source task only after remote publication
   and independent evaluation succeed. In a large repository, verify the
   published default-branch SHA directly. If branch protection prevents a
   direct push there, record a block and ask a task question. Test these gates,
   including protected branches and a remote push followed by a
   failed SQLite write.
   **Builds on** the existing branch naming and submission modes, clone
   locking, and submission review. Worktree creation, the checkout lock, and
   the size measurement are new.
   **Done when** a newer or missing remote tip, wrong repository, dirty or
   divergent checkout, and a changed default branch produce a recoverable result
   without overwriting work or marking an unmerged task complete. Verify that
   the last contributor merges and an independent agent evaluates the combined
   result, then fixes and pushes any failure under its current task. Verify that
   Git size includes LFS data without counting builds or ignored checkout
   files, and a repository above the limit waits for an eligible existing
   checkout on the default branch, never allocates a worktree, branch, or pull
   request, and receives the large-repository instruction.
2. **Manage worktree cleanup and startup guidance.** When a task and all its
   subtasks close, remove their worktrees on every machine that has the
   project. A reconciliation loop repeats the check and removes any that were
   missed. Add an agent-run hook that checks the host's managed worktree count
   against its configured local agent slots. At twice the slot count, clean up
   unused worktrees with committed, remotely recoverable work and ask a cleanup
   question about the remaining candidates that require a decision. Tell each
   agent launched in a task worktree to use that checkout and avoid creating
   another worktree.
   **Builds on** the task hierarchy, the reported machine checkouts, and the
   startup guidance builder.
   **Done when** tests cover an unfinished child, the final child completing,
   a machine that was offline at close, a worktree in use, the exact cleanup
   threshold, committed and pushed work, local-only changes, and startup
   guidance inside a managed worktree. Package and deploy Release A with the
   Go suite, race checks, and Linux, macOS, and Windows packaging.

### Release B: identity, conversation, and handoff

3. **Define identity and optional one-time migration support.** Map task, primary
   conversation, branch, enrolled machine, project, provider, slot, agent,
   session, execution instance, and provider thread. Use a separate migration
   script for this release to convert prior conversations to the new server
   format once. Merge each task's old conversations, in their original order,
   into one task conversation keyed by the task UUID, and keep the author of
   each entry. Verify the migrated records before deleting the superseded
   conversation records. Legacy links are outside the post-cutover contract.
   **Builds on** the existing conversation and event tables as the migration
   source. Inventory agent transcripts and any device-local entries before
   retiring local storage. Resolve each standalone source to its enrolled
   machine, project, provider and slot. Report unresolved mappings and keep
   their sources. Preserve each source stream's sequence. When task histories
   overlap, interleave their next entries by recorded time, breaking ties by
   source conversation ID. Scope imported event identities by source
   conversation and event ID so equal IDs in separate streams survive retries.
   The script lives outside the application and remains optional product
   support for general deployments. The operator authorized discarding the
   pre-v0.12 transcripts for this fleet; no physical deletion was performed.
   The versioned importer is not a runtime compatibility path.
   **Done when** a dry run and an interrupted migration produce one ordered
   conversation per task with every original entry, and keep different tasks'
   transcripts apart, the task-to-project bindings, and the canonical UUIDs.
   Verify that repeat execution cannot import or delete the same data twice.
   Verify the product's clean-install path starts empty. For an existing-data
   upgrade, verify the import preserves prior conversations before clients
   resume. These criteria validate the optional importer capability and do not
   gate the current fleet rollout.
4. **Make the server authoritative for agent identity.** Resolve or issue one
   durable agent UUID and name per enrolled machine, project, provider, and
   slot. Surface the identity to clients while requiring exact session and
   instance fences for mutations. Stamp new transcript entries and work actions
   with their author.
   **Builds on** worker pool slots and the `Origin` execution fence. The
   client-side name derived from the session ID is replaced.
   **Done when** a client restart preserves the name and agent UUID, two slots
   for the same provider on one machine have different agent UUIDs and names,
   concurrent slots remain independently fenceable, and a handoff preserves
   attribution.
5. **Unify task, conversation, and branch lookup.** Create the primary
   conversation with the task UUID and reuse existing task-branch naming.
   Key each agent's own conversation by its agent UUID. Remove the local
   transcript files.
   **Builds on** the existing event storage, sequence, and event-ID
   deduplication. The conversation key and owner model change, and
   desktop launch, approvals, automatic workers and headless runtime callers
   must use the server-backed path before removing `internal/localconversation`.
   During checkout read through a server sequence watermark, then consume
   subsequent entries from that sequence. On an append acknowledgement lost
   after commit, retry the same ID and return the original sequence. Fence
   stale retries across handoff and standalone truncation.
   **Done when** task creation, reopen, and lookup on two machines resolve the
   same UUID and branch. Verify that opening the same agent from a second
   enrolled device returns the same conversation UUID and transcript and keeps
   execution on the host. Verify ordered WebSocket appends, reconnect
   deduplication, and server-side export without a local transcript file.
   Verify immutable UUID and project bindings, and a new session that truncates
   the agent's thread and resends the initial instructions while reconnect
   preserves it.
6. **Implement one fenced ownership transition.** Give `fism` controllers a
   shared handoff path for explicit same-project delegation and automatic
   recovery. Validate project access, requested OS, checkout and worker
   eligibility, and the expected owner execution. Commit the new task and
   conversation ownership and handoff outcome atomically in SQLite. Keep
   retry scheduling in Go. Fence stale writes,
   preserve queued work, and reconcile commands already claimed by the old
   execution. For staged voluntary delegation, accept the
   sender’s confirmation into the local journal and finish the current turn
   before revalidating the remote commit and transferring ownership. Keep the
   cross-project tracker and target flow intact.
   **Builds on** `ReassignTask`, the conversation fence, and revoked
   conversations. Requires the Release A checkout path.
   **Done when** concurrent or stale handoffs cannot overwrite a newer owner,
   Linux → Windows → Linux uses one task, conversation, and branch, and dirty,
   unpushed, or unverifiable work leaves ownership with the sender. Verify one
   active writer, server transcript preload before startup, and that no
   credentials move with the handoff.
7. **Reconcile inactivity and verify continuation.** Count accepted actions
   and send at most one nudge per five-minute interval of runnable inactivity.
   Send two nudges and reassign at 15 minutes. Keep the observations needed
   to re-evaluate the window after restart. Let `fism` start a fresh
   pass from that state. Keep the work eligible for recovery when no suitable
   successor is available.
   **Builds on** the reclaim controller, which today sends two pings and
   requeues at 15 minutes. Preserve that timing and add the checkout-block pause and
   the shared handoff path from milestone 6.
   **Done when** end-to-end tests cover a failure shorter than 15 minutes, two
   unanswered nudges followed by reassignment, an activity reset, restart
   during the window, an unavailable target, a stale old execution, an inactive
   merge owner, and a missing or inaccessible branch that does not trigger
   repeated failover. Verify that a successor starts from the last published
   commit, can read prior context, test the existing branch, and complete the
   same task. Run the relevant race tests, Go suite, and desktop build.
8. **Package, stage, and verify the upgrade.** Rehearse package upgrade,
   backup, restore, continuation, and recovery. Importer and clean-install
   rehearsals are optional product-support checks on disposable copies only.
   For an optional importer rehearsal, use a copy with representative tasks,
   agent conversations, links, and managed worktrees; quiesce its writers,
   inventory device journals, and pass each journal to the importer with
   `--worker-journal` on dry run and apply. The importer must refuse an
   unreadable journal or one with undelivered entries. Verify imported counts,
   attribution, order, bindings, and receipt on that copy before testing
   rollback. None of these mapping, pending-result, receipt, writer-quiescence,
   or maintenance-window checks gates the current fleet rollout. Pre-v0.12
   history may be left unimported and archived; no physical deletion is part
   of this rollout. Separately verify that a clean install with no legacy
   sources starts with an empty transcript. Roll back by stopping upgraded
   writers and restoring the matched backup and previous binaries. Clients
   renegotiate with the upgraded gateway and establish new
   execution sessions using their own valid enrollment credentials. Reconnect
   by conversation UUID and fence old sessions from writing. Update the README,
   deployment instructions, and release notes with version and rollback steps.
   **Done when** the full Go suite, race checks, and Linux, macOS, and Windows
   packages pass, and a matching staging deployment completes upgrade,
   continuation, and rollback checks. Keep packaging success distinct from
   staging acceptance and production rollout. Verify Linux-to-Windows delegation and
   MacBook-to-Linux conversation continuation on an upgraded staging deployment.
   Verify rollback from a backup before promoting the release. After deployment,
   check provider failures, blocked checkouts, handoff outcomes, and cleanup
   decisions on the upgraded gateway and clients.

## Agreed decisions

- **Agent identity.** An agent is one slot for one provider in one project on
  one enrolled machine. Each has its own server-issued UUID and name and can
  have its own model and effort settings. A new slot is a new agent.
- **Conversation storage.** The server owns the transcript. Authorized agents
  append over WebSocket, and clients resume or export from the server. A task's
  primary conversation shares its task UUID. An agent's own conversation uses
  its agent UUID. Agents and conversations are separate records. Conversations
  remain distinct and the application never merges them. One agent execution owns writes at a
  time, and delegation swaps that agent. The successor preloads the existing
  server transcript during checkout. Client transcript views live in memory.
- **Large repositories.** Above the configurable 500 MB default, measured from
  the bare Git data including Git LFS and excluding builds and ignored working
  files, the repository stays on its default branch. No agent creates a
  worktree, branch, or pull request. Keep tasks queued until an eligible agent
  has an available checkout on the default branch.
- **Reassignment.** While a task is runnable, send a nudge after 5 and 10
  minutes without an accepted agent action. Reassign at 15 minutes, after an
  ownership and activity recheck. An accepted action resets the count. A
  checkout block or wait for human input pauses it. Reassignment discards the
  failed execution's unpublished work. Merge, evaluation, and review steps
  follow the same path.
- **Delegation authority.** Any agent may delegate its work when it cannot
  complete it. Amux forces delegation under the inactivity rule.
- **Credentials.** Out of scope. Each project decides how its agents obtain
  credentials, including project-run OpenBao or SSH provisioning. A handoff
  never transfers them.
- **Client upgrade.** Clients renegotiate with the upgraded server and establish
  fresh execution sessions using their own valid enrollment credentials. They
  resume the server transcript by UUID. The server fences old execution sessions.
- **Cutover.** Build only for the target formats, with no compatibility paths.
  A separate, version-specific script migrates prior transcripts into the
  server format once, merging each task's old conversations into its single
  task conversation, then deletes the superseded records after verification.
  General deployments may use the product's clean-install path when no legacy
  data exists. The operator authorized discarding pre-v0.12 transcripts for
  the current fleet; they are not visible in Release B. No physical deletion
  was performed. Import mapping, pending-result reconciliation, receipts, and
  maintenance windows are not fleet rollout gates. Legacy links are outside
  the new contract.
- **Immutable bindings.** Tasks stay in their original projects. Conversations
  stay bound to their task or agent UUID and original project. Cross-project
  delegation creates a new target task UUID. A new session in an agent's own
  conversation truncates the thread under the same agent UUID and resends the
  initial instructions.
- **Checkout blocks.** The worker records the block and retries. Waiting for a
  parent to publish, missing or unverifiable checkout evidence, and retryable
  gateway errors ask no task question; other checkout failures ask one task
  question per distinct reason.
- **Merge ownership and evaluation.** The last agent to commit and push merges
  upstream. An independent agent evaluates the combined result and commits and
  pushes any fix under its current task. See the [merge workflow](../worktrees.md#merge-on-completion).

See [task branch rules](../worktrees.md#task-branch),
[current delegation](../Operations.md#task-and-project-commands), and
[fleet conversation recovery](../Operations.md#fleet-conversation-recovery).
