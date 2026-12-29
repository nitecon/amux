---
name: amux
description: Use Amux for checkout exploration and durable memory, and its task and communication tools in bound agent sessions.
---

Use the Amux MCP tools registered for the current session. The session binds its
project, execution identity, and selected checkout. Keep project identity
separate from directory names, and use the selected checkout for relative paths.
For assigned work, read the assignment with `task_get`, use `task_comment` for
progress, and treat `task_ask` as the last resort: do what you can yourself,
settle open points with the other agents on the project, and reassign a task you
cannot complete. Ask the user only when no agent on the project can do or decide it.
You may comment with `task_comment` on any task of the project, including one
another agent works on; the comment is delivered to that agent. Set `reopen` to
true when the comment reports a problem the task's agent must fix: a finished
task returns to work and its original agent is started again with its history.
`task_agents` lists every machine of the project with its OS, providers, rank,
task agent limit, running task agents, free capacity and whether it has a
checkout. Use `task_agents` and `task_reassign` for an authorized handoff, and
`complete_work` to finish a task whose changes are committed and pushed. Check
the registered tool schemas for arguments and availability.

Commit task changes yourself, without attribution lines, bring them onto the
project's latest default branch and push. Finishing depends on the CI this
machine can see. When the project has visible CI, such as GitHub Actions
workflows in the checkout or runs visible through `gh`, first call `task_ci_wait`
with the task `id` and integer `minutes` (0–60), then wait for the run on
your pushed commit, for example `gh run watch <run-id> --exit-status` with that
commit's run ID, and fix the work until it is green. The declared wait pauses stalled-work nudges and automatic reassignment
while you stay connected. With no visible CI, treat the
project as offline and run its tests if it has any. Then call `complete_work`
with the full hash of the pushed commit. The task stays in progress until then.
A task that changed no files is finished with `task_done` and a null changeset.

For checkout work, use `code_read`, `code_symbols`, `code_symbol`, `doc_outline`,
and `doc_section`. A gateway-bound `code_symbol` can search the selected
checkout when `file` is omitted; local MCP calls should provide `file`. Use
`code_search` with `type` set to `symbol`, `file`, `knowledge`, or `all`.
`knowledge_get`, `knowledge_graph`, and `knowledge_refs` read the selected
knowledge/index view. When no gateway project is bound, code search and
knowledge lookup can use a local snapshot of the selected checkout.

The `amux tools` CLI accepts `--directory PATH`. Its `index` and `search`
commands work from a fresh local snapshot when `--project` is omitted; pass a
gateway project ID to use the gateway index. `knowledge get` and
`knowledge graph` resolve the project like memory does (`--project`, the bound
worker, then the Amux-owned checkout containing the current directory). Their
composed view (no `--import-directory`) uses the gateway whenever that
succeeds and a local snapshot only when no project resolves. With
`--import-directory` they read only that local import and never contact the
gateway; a resolved project, including one inferred from the worker or the
current directory, only checks the import's recorded scope.
`--directory` selects the checkout to read, not the project.
File and document
commands can operate on the selected checkout without gateway access. For
standalone pattern catalog operations, `amux tools patterns publish`, `check`,
and `use` use the configured gateway and selected checkout. Like every gateway
command they carry the caller: the bound worker when there is one, otherwise
the human caller of the enrolled device.

Use `amux tools index` to refresh checkout knowledge before relying on it;
`amux tools search` can make the selected index current and find relevant
knowledge. Bound native prompts may also receive relevant checkout knowledge
and active/latest gateway pattern guidance automatically. This prompt context
is separate from memory recall. Use `agent_identity` for registered persona
details; the first provider prompt carries current execution and host identity.

Use `project_message_*` and `project_messages_*` for authorized project
communication. Use the `artifact_*`, `design_review_*`, `spec_*`, and
`pattern_*` tools for their respective gateway workflows. A design review is
separate from a task submission review. Resolve an inbox thread using its root
message ID. Inspect the relevant record or thread before retrying a write whose
outcome was not confirmed; a design-review create is not deduplicated, and a
reused state-transition key can still apply a new state.

Memory commands use current gateway records. `amux memory projects` lists
available project IDs. Memory and gateway-backed `amux tools` commands select
the project themselves: an explicit `--project ID` wins, then the bound worker,
then the Amux-owned project checkout or task worktree containing the working
directory. Do not pass `--project` from an Amux-owned checkout. Use
`--scope global` for global memory; it rejects `--project` and does not need a
checkout. `amux memory get ID` finds a full ID or unique prefix in
any scope you may read; `--project` or `--scope` only decides which scope is
searched first. Project resolution never replaces
the worker identity that artifact, review, spec, pattern and message writes
require. Search and
context support `--only`, `--no-project-boost`, `--graph-depth`,
`--concept-type`, and `--tag`. Graph depth defaults to 1, 0 disables neighbors,
and effective depth is capped at 2. CLI search and MCP `memory_search` default
to 10 results; CLI context and MCP `memory_context` default to 5. `--only`
narrows results to a project already present in the selected gateway corpus.

In bound MCP sessions, the core tools are `memory_search`, `memory_store`,
`memory_get`, and `memory_update`. The additional current-record tools are
`memory_context`, `memory_recall`, `memory_forget`, `memory_copy`,
`memory_move`, `memory_prune`, `memory_okf_get`, `memory_okf_list`,
`memory_okf_graph`, and `memory_okf_put`. Where supported, `scope` selects project
or global memory (project by default); `only` narrows retrieval within the selected corpus. Recall
and CLI list do not increment access counts. CLI get accepts batches and unique
ID prefixes within the selected scope. CLI update, forget, move, and single-record
copy also accept unique prefixes of at least four characters. Copy and move require the record or
scope base revision. Prune previews by default; inspect its result before
applying deletion. `amux memory okf get` and `memory_okf_get` return a stored
document snapshot. Bound MCP memory tools use the gateway and share record IDs.
For a whole-scope move, CLI `memory move --all` previews and `--all --apply`
executes; MCP `memory_move` uses `all: true` and optional `apply: true`.
Obtain the source scope revision from CLI `amux memory projects` or MCP
`memory_projects` with `format: "json"`. The entire move commits together and preserves
IDs; inspect an uncertain result before retrying with a new revision.

For deletion by query, `amux memory forget --query QUERY` previews up to five
matches. Save the returned plan and apply it with `--plan-file FILE --apply`
in the same explicit scope. MCP `memory_forget_query` previews with `query`;
apply its returned `plan` with `apply: true`. Applying uses the captured IDs and
revisions without searching again. Inspect partial results before retrying a
conflict or uncertain outcome.

Use the current record’s revision when updating; on conflict, inspect the newer
record before retrying. `amux memory models install` downloads the pinned local
inference assets explicitly; `amux memory models check` verifies and exercises
installed assets without downloading them.

Store durable explanations, decisions, gotchas and reusable procedures in
memory so another agent can understand why and how with less context. Keep
progress, handoffs and current work details in the task. Use Git and tasks for
code versions, release facts and work history. Memory stays independent of
source code and Git/task history.
