# Gateway and task workflows

Amux exposes gateway task operations through the desktop task interface and
native MCP tools. The current public CLI does not register `amux tasks`,
`amux messages`, `amux submit-work`, or task identity overrides. Use the
interfaces below rather than those retired command names.

Desktop, headless clients, and stdio MCP read gateway settings from
`~/.amux/config.yaml`. Machine-specific settings come from
`~/.amux/device.yaml`. The server starts with `amux server --config PATH`.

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
configured gateway connection supplies credentials. `--project` selects a
gateway project and defaults to the worker's bound project. Mutations require
a bound native worker origin; `--agent-id`, when supplied, must match the
bound session. Reads such as `list` need a project but not a worker origin.
The CLI lists thread summaries; the native MCP `project_message_thread` tool
reads a full thread.

```sh
amux tools comms --project demo list --state unresolved --limit 50
amux tools comms --project demo send --subject 'Review handoff' 'Review context and findings.'
amux tools comms --project demo reply 81 'The follow-up is ready.'
amux tools comms --project demo recv
amux tools comms --project demo confirm 81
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

### Integrating an approved submission

After approval, or after Done when automatic review is disabled, an assigned
integrator uses `submit_work` with `task_id` and `integrate: true` from the
bound task conversation. The worker verifies the published task commit and
integrates it into the recorded target. The tool fetches the target itself. If
the target has moved, it merges the new target into the task worktree and
returns without publishing. Resolve any conflicts and stage them with
`git add`, verify the combined result, and do not commit; then run the same
`submit_work` call again to conclude the merge and publish. In pull request
mode, and when a rejected direct push falls back to a pull request, the
verified merge is published on `<task branch>-integration` as the pull request
head while the task branch stays at the approved submission; see
[Merge on completion](worktrees.md#merge-on-completion). If publication is
uncertain, inspect the task and remote state before retrying. A successful
integration still requires the independent evaluation and review workflow to
finish before the source task is done.

If the integration push succeeded but its gateway update was unconfirmed,
verify the remote commit and task state, then retry `submit_work` with the same
`task_id` and `integrate: true` to reconcile the recorded result.

For the current command and tool inventory, see
[`native-capabilities.md`](native-capabilities.md). For task checkout and
submission lifecycle details, see [`worktrees.md`](worktrees.md) and
[`goals/tasks.md`](goals/tasks.md).
