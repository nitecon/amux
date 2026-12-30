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
`task_claim`, `task_started`, `task_comment`, `task_ask`, `task_ci_wait`, `task_release`,
`task_user_review`, `task_done`, `complete_work`, `task_confirm_mutation`,
and `task_set_changeset`. A task agent can reclaim its own task, and
`task_claim` on another queued task returns a conflict and leaves that task
queued for a fresh task agent. Tool arguments use `id` for an existing task. For
example, `task_create` accepts `title`, optional `parent`, `root_reason`,
`specification`, and `notify_results`. Normal work should provide a fitting
`parent`. A root task is allowed only for an explicit user request
(`root_reason: "user-directed"`) or a core-principle finding
(`root_reason: "principle"`); both require a nonempty `specification` and must
omit `parent`. `task_delegate` accepts `title`,
`target_project`, optional `parent`, `specification`, and `notify_results`.
When called from a task conversation, delegation defaults `parent` to that
conversation's task. Standalone MCP has a narrower task-tool set.

`task_comment` accepts `id`, `body` and optional `reopen`. Any registered agent
of the project may comment on any of its tasks; a comment on a task another
agent is working on is delivered to that agent in its task conversation. Set
`reopen` to `true` when the comment reports a problem the task's agent must
fix: a done task returns to work and its original agent is started again with
its history. `amux tasks comment` posts a human comment. On an ordinary task in
Done or User review, a non-empty human comment returns the task to the queue
automatically. On a delegated tracker, it resumes the target task. Completing
the work again triggers the usual completion reviews.

Cross-project `task_delegate` creates a source tracking task and a linked target
task. Target completion makes the tracker available for inspection; closing an
unfinished tracker does not complete the target or accept its result. Inspect
both projects before retrying an uncertain delegation. `task_update_delegation`
updates the shared contract and mirrors its title, description, specification,
and labels to the linked target. This differs from same-project `task_reassign`,
which transfers the existing task and conversation.

## Project agents and OS routing

`task_agents` lists every machine that runs task agents for the project, busy
machines included, and accepts optional `os` (`linux`, `macos`, or `windows`).
Each entry has `machine_id`, `hostname`, `os`, `providers`, `rank` (1 is
preferred for automatic assignment), `max_task_agents`, `running_task_agents`,
`free_task_agents` and `has_checkout`. Task and standalone conversations can
both call it, for example to decide where OS-specific work can run. `task_reassign` previews a handoff with `id`,
`machine_id`, `provider`, and optional `instructions`. Confirm with the same `id`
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

To decline a review you own, call `task_release` with its `id` and a `reason`
of 1 to 4096 bytes. Only an owned review accepts this optional argument. The
gateway records the reason as a comment and sets `changeset` to `null`.
The release records no verdict and leaves the source task unchanged.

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
in the device settings, or a checkout bound by the running client. If none of
these sources supplies a project, `list`, `recv`, and all write commands fail
and name the project selection options.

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
thread list before deciding whether to retry. `whoami` reports configured gateway information
and can show an unresolved project or a missing worker binding without contacting
the gateway.

## Finishing work

An agent commits and pushes its own changes: commit without attribution lines,
bring the commit onto the project's latest default branch and push it. Where the
project has CI the machine can see, first call the MCP `task_ci_wait` tool with
the task `id` and integer `minutes` (0–60), then block on the run, for example
`gh run watch <run-id> --exit-status`, until the pushed commit is green;
otherwise run the project's tests.

Then call the native MCP `complete_work` tool with `commit`, the full hash of
the pushed commit. `id` is optional and defaults to the task the conversation
works on. The caller must own the task. The tool records a
`Work completed: <hash>` comment and moves the task from In Progress to Done;
reviews and follow-up tasks check out that commit. A task that changed no files
is finished with `task_done` and a null changeset.

For the current command and tool inventory, see
[`native-capabilities.md`](native-capabilities.md). For task checkout and
lifecycle details, see [`worktrees.md`](worktrees.md) and
[`goals/tasks.md`](goals/tasks.md).
