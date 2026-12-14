# Gateway and task workflows

Amux exposes gateway task operations through the desktop task interface, the
`amux tasks` commands for the person at an enrolled device, and native MCP
tools for agents. The CLI does not register `amux messages`, `amux submit-work`,
or task identity overrides; use the interfaces below instead.

Desktop, headless clients, and stdio MCP read gateway settings from
`~/.amux/config.yaml`. Machine-specific settings come from
`~/.amux/device.yaml`. The server starts with `amux server --config PATH`.

## Tasks from the command line

`amux tasks` gives the person at an enrolled device the same task operations
as the desktop. It uses the gateway connection in `~/.amux/config.yaml` and
acts as the authenticated human caller, so it carries no agent identity. Every
subcommand prints JSON.

```sh
amux tasks create --project demo --specification 'Describe the work' 'Title'
amux tasks list --project demo --status todo --status in_progress
amux tasks get --project demo <task-id>
amux tasks comment --project demo <task-id> 'Comment text'
amux tasks park --project demo <task-id> 'Decision the user must make'
amux tasks resume --project demo <task-id>
amux tasks close --project demo <task-id>
amux tasks agents --project demo
amux tasks questions
amux tasks answer <question-id> 'Answer text'
```

`create` also accepts `--specification-file`, `--parent`, `--goal`, and a
repeatable `--label`. `park` moves a queued or in-progress task to user review
with the decision you give it, and `resume` returns a task in user review to
the queue. `agents` lists agent presence for the project. `questions` lists the
unanswered agent questions in every project; `answer` takes a question `id`
from that list and needs no project.

Without `--project`, the project is the Amux-owned project checkout or task
worktree that contains the working directory.

These commands are refused inside a bound Amux worker (when
`AMUX_AGENT_SESSION_ID` or `AMUX_AGENT_INSTANCE_ID` is set). An agent uses the
task tools below, which record its identity and apply the agent workflow
checks.

## Tasks and routing

In a bound native MCP conversation, task tools include `task_list`, `task_get`,
`task_create`, `task_delegate`, `task_update_delegation`, `task_set_requester`,
`task_claim`, `task_started`, `task_comment`, `task_ask`, `task_release`,
`task_user_review`, `task_done`, `task_finish_review`, `task_confirm_mutation`,
and `task_set_changeset`. Tool arguments use `id` for an existing task. For
example, `task_create` accepts `title`, optional `parent`, `root_reason`,
`specification`, and `notify_results`. Normal work should provide a fitting
`parent`. A root task is allowed only for an explicit user request
(`root_reason: "user-directed"`) or a core-principle finding
(`root_reason: "principle"`); both require a nonempty `specification` and must
omit `parent`. `task_delegate` accepts `title`,
`target_project`, optional `parent`, `specification`, and `notify_results`.
When called from a task conversation, delegation defaults `parent` to that
conversation's task. Standalone MCP has a narrower task-tool set.

Cross-project `task_delegate` creates a source tracking task and a linked target
task. Target completion makes the tracker available for inspection; closing an
unfinished tracker does not complete the target or accept its result. Inspect
both projects before retrying an uncertain delegation. `task_update_delegation`
updates the shared contract and mirrors its title, description, specification,
and labels to the linked target. This differs from same-project `task_reassign`,
which transfers the existing task and conversation.

## Project agents and OS routing

`task_agents` lists current project agents and accepts optional `os` (`linux`,
`macos`, or `windows`). `task_reassign` previews a handoff with `id`,
`recipient_session_id`, and optional `instructions`. Confirm with the same `id`
and the returned preview in `handoff`, setting `proof.confirmed` to `true`.
Confirmation is accepted pending completion of the current provider turn; finish
the reply promptly. This is project-agent routing, not local CMUX
`session --peers` discovery.

### Requesting task results

Set `notify_results: true` when creating or delegating a task to subscribe the
current execution to its results. `task_set_requester` accepts `id` and optional
`clear` to manage the subscription. A requester is separate from the task's
executor; delivery is checked against the exact native execution.

## File changes and task transitions

When `task_done`, `task_release`, or `task_user_review` asks for a changeset,
provide `changeset` as the full array of modified, added, and deleted paths, or
JSON `null` when no files changed. If the server asks for a separate
confirmation, first call `task_confirm_mutation` with `id`, then call
`task_set_changeset` with `id` and `changeset`. Confirmation alone does not
move the task. Task tools use the configured conversation and project identity;
available operations depend on the conversation type.

## Project messages

Use `amux tools comms` for project message threads. Its subcommands are `send`,
`reply`, `action`, `recv`, `confirm`, `resolve`, `list`, and `whoami`. The
configured gateway connection supplies credentials. The gateway project is
selected in this order: an explicit `comms --project ID`; the bound worker's
`AMUX_GATEWAY_PROJECT`; the Amux-owned checkout containing the working
directory, meaning a managed task worktree, a checkout listed under `projects`
in the device settings, or a checkout bound by the running client. From any
other directory the command fails and names these options.

`recv` and every write (`send`, `reply`, `action`, `confirm`, `resolve`)
require a bound native worker origin, and the selected project must be the
worker's bound project; `--agent-id`, when supplied, must match the bound
session. Checkout resolution selects the project only and never stands in for
the worker. `list` needs a resolved project but not a worker origin, so it also
runs from an Amux-owned checkout in a plain terminal.
The CLI lists thread summaries; the native MCP `project_message_thread` tool
reads a full thread.

```sh
# From a registered project checkout or managed task worktree; no worker needed.
amux tools comms list --state unresolved --limit 50
# From any directory, select the project explicitly.
amux tools comms --project demo list --state unresolved --limit 50
# Inside a bound Amux worker.
amux tools comms send --subject 'Review handoff' 'Review context and findings.'
amux tools comms reply 81 'The follow-up is ready.'
amux tools comms recv
amux tools comms confirm 81
```

Message IDs are positive gateway-local integers, not task UUIDs. A send, reply,
or action can have an uncertain outcome if its response is lost; inspect the
thread list before deciding whether to retry. `whoami` reports local bound
identity and configured gateway information; it does not perform a gateway
identity lookup.

## Submitting work

In a bound task conversation, use the native MCP `submit_work` tool with
`task_id`, `message`, and `paths` (an array of changed paths). Optional
`resume_commit` publishes a previously created task commit without creating
another commit; supply the same task and exact path list. Submission checks the
owned task and checkout, commits only the selected changes, publishes according
to work-submission settings, and posts a result comment. It does not complete
the task. There is no standalone public submit-work CLI in the current command
registration.

An uncertain result comment is not automatically retried. If publication fails
after a local commit, follow the reported recovery instructions; use
`resume_commit` only after verifying the exact commit and paths. Keep unrelated
working-tree changes intact.

Recovery requires a single-parent commit at the current `HEAD`, exactly one
matching `AmuxID` task trailer, and a commit that changes exactly the supplied
paths. The selected paths must be clean, and the index must have no unresolved
conflicts. If recovery reports a retained stash, preserve its recorded ID.
Resolve and restore the staged and unstaged work before dropping only that
verified stash; do not clear the stash list or discard unrelated drafts.

#### Packaging CI for amux task branches

This applies only when the bound repository is `github.com/nitecon/amux` and
the task branch starts with `amux/`; other projects are unaffected. The
submission result comment ends with `Packaging run: <run URL>`, or, if the run
lookup fails within 20 seconds, `Packaging lookup failed (...). Exact commit
checks: https://github.com/nitecon/amux/commit/<sha>/checks`. The reviewer must
require a successful packaging push run for the submitted SHA: while it is
queued or running, monitor the linked checks; if it is absent after five
minutes, or still pending after the workflow timeout (60 minutes), record the
SHA and checks URL and return the task for CI repair; return failed or
cancelled runs with the run URL.

### Integrating an approved submission

After approval, or after Done when automatic review is disabled, an assigned
integrator uses `submit_work` with `task_id` and `integrate: true` from the
bound task conversation. The worker verifies the published task commit and
integrates it into the recorded target. If the target has moved or publication
is uncertain, inspect the task and remote state before retrying. A successful
integration still requires the independent evaluation and review workflow to
finish before the source task is done.

For [amux task branches](#packaging-ci-for-amux-task-branches), integration
also requires a successful packaging push run for the submitted commit. When
the merge produces a new commit, the worker pushes it to
`amux/integration/<task branch suffix>/<sha>` and publishes exactly that
commit to the target only after its packaging run also succeeds. The candidate
ref is removed after a verified integration or when the target moved; a pending
candidate is kept for retry. The lookup uses `gh api` on the worker host.

- `packaging still running; monitor the run then retry integration`: wait for
  the run to finish, then retry `submit_work` with `integrate: true`. No user
  question is raised.
- `no packaging push run for <sha> on <branch>; ...`: merge the current main
  into the task branch and resubmit so GitHub creates the push run.

If the integration push succeeded but its gateway update was unconfirmed,
verify the remote commit and task state, then retry `submit_work` with the same
`task_id` and `integrate: true` to reconcile the recorded result.

For the current command and tool inventory, see
[`native-capabilities.md`](native-capabilities.md). For task checkout and
submission lifecycle details, see [`worktrees.md`](worktrees.md) and
[`goals/tasks.md`](goals/tasks.md).
