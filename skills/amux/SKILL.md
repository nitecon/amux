---
name: amux
description: Work in an Amux-bound agent session using its task, checkout, communication, artifact, and memory tools.
---

Use the Amux MCP tools registered for the current session. The session binds its
project, execution identity, and selected checkout. Keep project identity
separate from directory names, and use the selected checkout for relative paths.
For assigned work, read the assignment with `task_get`, use `task_comment` for
progress, and use `task_ask` when a decision
is needed. Use `task_agents` and `task_reassign` for an authorized handoff, and
`submit_work` for the bound worker's submission when available. Check the
registered tool schemas for arguments and availability.

For checkout work, use `code_symbols` and `code_symbol` to inspect symbols,
`code_search` for symbol or file search, and `code_read` for source. The native
`amux tools` commands provide checkout operations; `--directory` selects the
checkout and indexed commands also require the gateway project. Knowledge
resource lookup and some search modes may still require the bundled helper.
For standalone pattern catalog operations, `amux tools patterns publish`,
`check`, and `use` use the configured gateway and selected checkout without
claiming the bound MCP session identity.

Use `project_message_*` and `project_messages_*` for authorized project
communication. Use the `artifact_*`, `design_review_*`, `spec_*`, and
`pattern_*` tools for their respective gateway workflows. A design review is
separate from a task submission review. Resolve an inbox thread using its root
message ID. Inspect the relevant record or thread before retrying a write whose
outcome was not confirmed; a design-review create is not deduplicated, and a
reused state-transition key can still apply a new state.

For current gateway memories, use `amux memory projects` to inspect available
project IDs, then select `--project ID` or `--scope global` explicitly with
`amux memory list`, `recall`, `get`, `store`, `update`, `forget`, or `search`.
CLI `get` accepts batches and unique ID prefixes of at least four characters
inside the selected scope. List and recall support type, all-tags and limit
filters without recording accesses. `amux memory okf get` returns the stored OKF
document snapshot. In an Amux-bound session, memory store/get/update/search and
startup recall use the native gateway path and share gateway record IDs.
Structured edits require complete current metadata; conflicts preserve the
newer record and need reconciliation before retrying.

Store durable explanations, decisions, gotchas and reusable procedures in
memory so another agent can understand why and how with less context. Keep
progress, handoffs and current work details in the task. Use Git and tasks for
code versions, release facts and work history. Memory stays independent of
source code and Git/task history.
