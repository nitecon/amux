# Agent instructions

amux delivers operational guidance inside each agent session. It does not
install operational command manuals in user-level root harnesses or introduce
provider hooks. Repository instruction files remain untouched. Launches disable
Claude local task tools and Codex `update_plan` through launch parameters,
without editing provider config.

## Upgrading from the retired installer

The former opt-in Agent Instructions installer (`amux harness install`) added
task-tool restrictions to provider settings that persist after the installer is
removed. This can affect standalone provider sessions. amux launches continue to
apply task-tool restrictions through launch parameters.

If you want to remove only the settings previously added by amux, edit the
relevant provider configuration and remove these entries:

- Claude: `permissions.deny` in `~/.claude/settings.json` (or
  `$CLAUDE_CONFIG_DIR/settings.json`): `TaskCreate`, `TaskGet`, `TaskList`,
  `TaskUpdate`, and `TodoWrite`.
- Codex: `tools.update_plan.enabled` in `~/.codex/config.toml` (or
  `$CODEX_HOME/config.toml`): remove `enabled = false` if amux added it.

Preserve unrelated and intentionally configured settings. Restart the provider
session for the changes to take effect.

## Contextual guidance

Session start/resume and explicit `/clear` receive current task-policy and tool
hints plus relevant durable memories. Desktop guidance waits for an idle agent
with an empty composer and uses the same native process verification and fenced
terminal queue as task notifications. A changed draft cancels background guidance.
Amux serves its MCP tools, and the startup instructions that accompany them,
only to provider sessions it launches. Those instructions carry tool guidance
without recalled memories; bound managed turns, including bound own
conversations, receive memory recall with each prompt instead. Claude or Codex
sessions started independently of Amux receive no Amux startup instructions or
automatic memory context, and can look memory up with the `amux memory` CLI.
Codex's configured developer instructions are preserved.

Task assignments receive task identity, concise workflow hints and durable recall
based on the task. Updates and results retain their existing ownership and
informational boundaries. Hints cover reading and claiming work, fitting parent
scope, cross-project delegation, finishing with the `complete_work` MCP tool,
and escalation. Asking the user is the last resort: an agent does what it can
itself, settles open points with the other agents on the project through task
comments and project messages, and reassigns a task it cannot complete. Only when
no agent on the project can do or decide it does it ask with `task_ask` (rather
than only a comment, conversation reply,
or moving the task to User review).
Any registered agent of a project, chat agents included, may comment on any
task of that project. A comment on a task another agent is working on is
injected into that agent's task conversation, and a parked agent is hosted
again to read it.
Hints also tie completion to visible CI. The agent commits and pushes its own
work onto the project's default branch. Where the project has CI the machine can
see, such as GitHub Actions workflows in the checkout or runs visible through
`gh`, it first calls `task_ci_wait` with the task `id` and integer `minutes`
(0–60), then blocks on the run, for example `gh run watch <run-id> --exit-status`,
until the pushed commit is green (see [stalled-work recovery](gateway-delivery.md)). Where no CI is visible, it
treats the project as offline and runs the tests if any exist. It then calls
`complete_work` with the commit hash, which moves the task from in progress to
done.
Substantive untracked work should be associated with a fitting task. Use task tool
responses directly rather than parsing command output.

Agents normally create subtasks with `task_create` and its `parent` field.
Root-task exceptions use `task_create` with `root_reason` and `specification`:
`user-directed` records an explicit user request, and `principle` records a
concrete DRY/refactor or similar core-principle finding. The specification must
record the request or finding, evidence and bounded acceptance criteria. Reasons
cannot accompany a parent. Otherwise, ask the user to create the root. Review
findings and cross-project handoffs still require fitting parents.

Available MCP tools determine the tools-first block near the top of session
startup instructions (derived from the registered MCP catalog for MCP servers
and from the bound project configuration for Codex developer instructions).
The first task assignment prompt includes the fixed full tools-first checklist
near the top, including for reviews and delegated completion inspections.
When a task conversation already has a prompt, a new worker claim receives a
short continuation message with the task identity and instructions to use
`task_get`, read the latest comments, and continue with its existing history.
This applies to reopened review fixes and resumed work without repeating the
opening checklist or task specification. Agents are
directed to use Amux MCP tools first for project file operations and keep shell
use focused on builds, tests, Git, and operations unsupported by Amux MCP: code
exploration uses `code_search`, `code_symbols`, `code_symbol`, and `code_read`;
file search and editing use `grep`, `sed` (previewing substitutions before
writes), and `file_ops`; Markdown documentation uses `doc_outline` then
`doc_section`; and knowledge lookup uses `memory_context`, `memory_search`,
`memory_get`, `memory_okf_list`, and (when bound to the gateway)
`pattern_search`, alongside `memory_store` and `memory_update` for durable
lessons.

Task creation no longer asks agents to select General or Software. On completion,
release, User review or cancellation, the tool workflow asks whether files were
mutated. Reply with a `changeset` array of every changed path, or explicit null
when no files were changed; omission leaves the task unchanged. For completion
and User review, call `task_confirm_mutation` with the task `id`, followed by
`task_set_changeset` with the same `id` and a `changeset` array. With no mutations,
call `task_set_changeset` with the task `id` and `changeset: null` directly. The
final call finishes the recorded transition, preserving the User review action.
Follow-ups require the same requesting execution and unchanged task; repeat the
original transition if either changed. Internal classification is
updated by the response workflow, never chosen when creating work. This question
comes from the tool response, without an additional terminal injection.

With automatic reviews enabled in Settings > Gateway > Task automation, completing
main work with confirmed file changes queues separate code and documentation
reviews under the original task. No file changes means no automatic reviews.
Generated review/documentation tasks never create another review workflow,
including when they report changed files. Reviewers inspect the original change
and do not edit implementation or documentation during review. A reviewer
reports confirmed defects caused by the reviewed change with one `task_comment`
on the source task with `reopen` set to true: the task returns to the queue
reserved for the agent that finished it, which is started again with its
history, fixes the problem and finishes with `complete_work`. That completion
queues reviews again, except for a stage whose earlier review is still open.
A separate finding task is only for a problem outside the reviewed task. A
result with no findings is an ordinary comment. The server switch
applies immediately across projects; disabling it preserves already queued reviews.

Recall calls durable `memory search`, never `memory context` or WorkingContext.
It has a five-second timeout and a bounded output. Unchanged recall is suppressed
within the same context. Explicit context restoration permits recall again.

## Idle memory review

Each session work cycle allows one idle memory-review injection. A fresh session,
a new task assignment or explicit context clear begins a cycle. Resume, restart,
comments, ordinary messages and busy/idle changes do not re-arm it. Repeated
assignments for the same task do not re-arm it or clear context again. The legacy
classification no longer gates this optional review.

The allowance is persisted before dispatch in the amux state directory under
`guidance/<session-id>.json`. It belongs to the session rather than the project
directory. An uncertain or failed dispatch consumes the allowance; it is not
retried automatically. New task delivery preempts background guidance. Storage
failures suppress memory review and are reported in `queue.log`; task delivery
can continue without guidance bookkeeping.

The review asks the agent to consider durable decisions, corrections, conventions
and discoveries; search and inspect existing memories; update a matching memory
where appropriate; and store a new memory only when useful. No write is required.
Routine progress, transient logs and source-recoverable facts do not qualify.
No shared project handoff buffer is used for recall or session state.
