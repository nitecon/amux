# Native tools, memory, and reliable task execution

Status: proposed execution checklist. Start this goal explicitly. An unchecked
milestone is incomplete; a source change or green unit test alone does not
establish that the running fleet is fixed.

## Outcome

Codex and Claude reliably receive and execute work in the correct task checkout.
Amux provides the functionality agents currently obtain from agent-tools and
memory through native Go code, so the original applications can be retired.
Project memory survives worktree creation, reassignment, cleanup, and changes
of machine. Code results describe the checkout the agent is actually editing.

## Required boundaries

- One `tools/` directory and Go package owns code, filesystem, Markdown, index,
  and knowledge functionality. Use `tools/tools.go` as its public entry point.
- One `memory/` directory and Go package owns memory records, retrieval, working
  context, and import functionality. Use `memory/memory.go` as its entry point.
- Keep implementation files inside those packages. Do not introduce sibling
  packages such as `tools-client`, `tools-runtime`, or `memory-store`.
- CLI commands under `cmd/`, MCP registration under `mcp/`, and authenticated
  gateway routes are thin adapters. Share the owning package's implementation
  across desktop, headless, MCP, and CLI execution.
- Reuse gateway authorization, enrolled transport, SQLite infrastructure,
  configuration loaders, identity, providers, and worktree management. Move
  existing tool and memory domain implementation into its owning package as it
  is replaced; do not leave a second implementation behind.
- Persist authoritative memories, knowledge, and indexes in gateway SQLite.
  Local derived caches must be rebuildable. Read checkout files locally.
- Keep gateway project identity separate from checkout identity. Persisted
  code indexes must distinguish repository, checkout content/revision, and
  parser version. Never return another branch's source positions as current.
- Work only inside this repository. Changes to the original applications or
  host installation belong to their owning projects. Discuss compatibility
  paths and data migrations before implementing them.
- Keep changes simple and scoped. Inventory existing solutions before adding
  dependencies; establish cross-platform packaging before committing to a
  parser or inference runtime.

The existing [incorporation specification](../tools_memory_incorporation.md)
supplies pinned-reference and execution-parity requirements. This goal extends
its twelve-tool scope to the broken CLI and skill workflows of both original
applications. Keep that specification consistent with this checklist.

## 1. Stabilize providers and worker recovery

- [ ] Reproduce Codex startup failure and Claude cycling with current client
  and gateway builds. Separate provider protocol failures from journal,
  presence, ownership, and checkout failures.
- [ ] Repair stale pool slots pointing to absent current-format worker runs.
  Preserve historical records, active current runs, stable agent identity,
  and report sequence; rotate the abandoned execution instance. The user has
  approved this narrow startup repair, without importing old transcripts.
- [ ] Check retired instances, restart recovery, follow-up conversations,
  provider exits, cancellation, and temporary gateway loss. Preserve exact
  ownership fences and keep failed recovery from repeatedly taking capacity
  away from healthy work. Make blocked execution diagnosable.
- [ ] Verify fresh and resumed Codex and Claude sessions receive real task
  prompts, run tools, publish results, and become available for subsequent
  work. Verify both desktop and headless paths.

Exit: deterministic regression tests pass and the candidate runtime demonstrates
successful dispatch and execution for both providers. Record build revision,
task IDs, and observed results. Do not mark this complete from presence alone.

Investigation on 2026-12-06 found an installed Codex pool slot referencing a run
present only in the preserved pre-v0.12 journal. Current startup reports
`worker pool state conflict` indefinitely. A narrow repair and regression test
are being prepared with this goal file. Claude had a live task process at
inspection time; its reported inconsistency still needs independent diagnosis.

## 2. Stabilize checkout and worktree execution

- [ ] Exercise author, reviewer, child-task, completed-parent follow-up, and
  cross-machine handoff checkouts with real Git repositories.
- [ ] Verify initial provisioning, existing task branches, interrupted setup,
  remote advancement, dirty or diverged worktrees, and missing local folders.
  Never reset or remove uncommitted or unpushed user work.
- [ ] Verify restart and follow-up reopen the correct checkout and native
  session. Cover tasks in user review and completed tasks where follow-up
  conversation is supported. Avoid silently resuming in the main checkout.
- [ ] Verify checkout locks remain held during execution, submission and
  cleanup cannot race, and a blocked checkout is reported without cycling
  healthy workers or acknowledging work that never executed.
- [ ] Exercise large-repository shared-checkout behavior and supported
  submission modes; preserve existing protected-branch behavior.

Exit: create → assign → edit → submit → review → integrate → cleanup succeeds;
restart and reassignment recover at each durable boundary on supported platforms.
Preserve evidence for the previously failing cases.

## 3. Inventory functionality and establish native package ownership

- [ ] Inventory actual installed/pinned binary commands, MCP tools, injected
  skills, hooks, startup recall, and stored data. Record each capability's
  native entry point, dependencies, validation, and retirement status.
- [ ] Include file operations, tree/list/read/grep/sed, symbols, indexing,
  search, summary, references/imports/implementations, Markdown, OKF and
  knowledge graphs; also comms, artifacts, reviews, specifications, patterns,
  and identity workflows that agents still use.
- [ ] Include memory store/get/update/search/context/recall/list/forget,
  project listing and scope changes, working context, OKF operations,
  maintenance, hooks, and push/pull behavior. Distinguish already-native
  equivalents from missing capabilities. Do not port obsolete self-updaters
  merely to reproduce the old application's packaging.
- [ ] Place native implementations in `tools/` and `memory/`. Relocate existing
  development executables currently under `tools/` to appropriate `cmd/`
  locations, updating packaging and callers, so `tools/` has one clear owner.
- [ ] Capture reference execution fixtures, versions, licenses, notices, and
  response/error contracts. Reuse existing behavior instead of inventing
  replacement APIs. Record deliberate product changes for user discussion.

Exit: every in-use capability has an explicit destination and acceptance check;
the inventory covers more than the existing twelve MCP tools.

## 4. Native filesystem and document tools

- [ ] Implement checkout reads, directory views, file operations, deterministic
  text search/editing, and Markdown outline/section lookup in `tools/` using
  the inventory and existing semantics.
- [ ] Share checkout resolution and path policy; verify relative and absolute
  paths, symlinks, Unicode, CRLF, ignore rules, binary files, missing paths,
  cancellation, and bounds appropriate to each operation.
- [ ] Expose the same implementation through amux CLI and MCP. Verify file and
  document operations that need only checkout data work without the gateway.

Exit: production amux executes parity fixtures without the agent-tools binary;
editing and file operations preserve their documented preview/write behavior.

## 5. Native symbols, indexing, and knowledge

- [ ] Validate a parser integration on Linux, macOS, and Windows, covering the
  languages and declaration forms used by the reference tools.
- [ ] Implement symbols, source extraction, index build/update, symbol/file
  search, summary, references, imports, and implementations in `tools/`.
- [ ] Implement OKF validation, lookup, graph traversal, and required
  import/export behavior; share symbol and resource identities.
- [ ] Index two task worktrees at different commits. Edit, rename, delete,
  switch, and remove checkouts; verify lookup returns the correct source and
  stale positions are invalidated. Cover uncommitted content and concurrency.
- [ ] Reuse native task, comms, artifact, review, specification, and pattern
  services for inventory workflows; add only missing owning-package behavior.

Exit: real parser/index/graph execution matches reference fixtures and works
from a fresh worker. Removing a worktree cannot remove project knowledge or
cause another checkout to reuse its stale code index.

## 6. Native memory and startup context

- [ ] Move memory domain behavior into `memory/`, reusing existing gateway
  records, revisions, tombstones, validation, and project authorization.
- [ ] Implement the inventoried record, scope, working-context, and OKF
  operations with consistent MCP and CLI behavior. Preserve IDs and metadata.
- [ ] Implement keyword and semantic retrieval with measured reference
  ranking. Validate inference/model licensing and cross-platform packaging;
  do not silently replace hybrid retrieval with keyword-only search.
- [ ] Use one retrieval path for explicit search and provider startup recall.
  Bound recall latency/output and preserve startup behavior on retrieval failure.
- [ ] Verify one project's memory from two different worktrees and a fresh
  enrolled machine. Check authorized global scope and denied cross-project
  access, including prefix lookups and working context.

Exit: memory workflows and startup recall run without the memory executable;
record edits and retrieval are visible across clients with correct scope.

## 7. Preserve existing durable data and workflows

- [ ] Inventory durable memory, working context, knowledge, links, revisions,
  and tombstones that cannot be rebuilt from source. Present explicit import
  mappings and discuss migration choices before implementation.
- [ ] Provide resumable, idempotent import through authenticated amux APIs.
  Keep source data read-only and retain rollback evidence. Rebuild derived
  indexes from the correct checkouts instead of treating old positions as valid.
- [ ] Compare source and destination counts, scopes, IDs/mappings, revisions,
  links, deletion state, and representative retrieval results. Verify duplicate
  retries, conflicts, partial failure, and cross-machine reads.
- [ ] Replace skill/hook guidance with the shipped amux entry points. Delegate
  changes owned by other repositories; keep a tracked retirement dependency.

Exit: required durable data and in-use workflows are accounted for; import can
be rerun safely and agents can continue without either original application.

## 8. Cut over, package, and verify the running fleet

- [ ] Run the full inventoried acceptance matrix against production amux CLI
  and MCP stdio. Verify tool discovery, arguments, errors, results, and side
  effects, with both original binaries absent from the installation and PATH.
- [ ] Remove production helper subprocesses and bundled-helper packaging only
  after their native replacements and data gates pass. Update installation,
  upgrade, skill, configuration, and troubleshooting documentation together.
- [ ] Run `go build ./...`, relevant tests, affected build-tag variants, and
  packaging checks. Commit scoped changesets, push, and verify exact-revision
  CI; diagnose failures before further changes.
- [ ] Validate packaged Linux, macOS, and Windows installations. Run actual
  desktop and headless assignments with both Codex and Claude calling native
  code and memory tools, completing review/handoff, and receiving later work.
- [ ] Coordinate runtime rollout through supported owning-project workflows.
  Record installed revision and live execution evidence before closing the goal.

Exit: the original applications are unnecessary for the supported workflows,
durable data is retained, and live fleet execution demonstrates the full path.
