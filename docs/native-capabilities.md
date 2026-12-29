# Native tools and memory capability inventory

This inventory records the compatibility surface to retire the helper
applications. It is a source and repository inspection, not an implementation
or parity claim. Detailed acceptance requirements remain in
[`tools_memory_incorporation.md`](tools_memory_incorporation.md) and
the local native execution checklist tracked outside the repository.

## Current resolved decisions

These policy decisions supersede any initial-baseline “pending” wording below;
they do not claim implementation or acceptance is complete.

- Retrieval will boost bound-project results by 1.5 and global memory by 1.25
  over other projects, which are searched only when the caller is authorized.
  The boost multiplies scores, so a stronger match from another project can
  rank above a bound-project result. Enrolled sessions across machines share
  project-wide access.
- Repository-backed knowledge and version history use Git. Do not add
  canonical resource/version/history database tables. Derived code and search
  indexes remain rebuildable.
- Working context belongs to the task workflow and is excluded from memory.
- Aggregate device access counts are approved.
- Resumable legacy import followed by cleanup is approved. Keep source data
  unchanged through verification; delegate mutations in external projects to
  their owners.
- Go regexp semantics are the selected contract; Rust-regex parity is not
  required.
- Session peers cover enrolled machines project-wide.

## Current native retrieval and peers

Memory commands and gateway-backed `amux tools` commands (`comms`, `session`,
`artifacts`, `reviews`, `specs`) resolve the gateway project in one order: an
explicit `--project ID`; the bound worker (`AMUX_GATEWAY_PROJECT`); the
Amux-owned checkout containing the working directory. A checkout is a managed
task worktree under the worktree root, a checkout listed under `projects` in
the device settings, or a checkout bound by the running client. The directory
name and the Git remote are never read for this. From any other directory the
command fails and names these three ways to select a project. Resolution
selects the project only; commands that require a worker identity still
require it.

`amux tools knowledge get` and `knowledge graph` use the same order but treat a
failed resolution as local mode. Their composed view (no
`--import-directory`) reads through the gateway whenever a project resolves
and from a fresh local snapshot when none does. With `--import-directory` they
read only that local import and never contact the gateway; a resolved project,
whether explicit or inferred from the bound worker or the working directory,
is used only to check the import's recorded scope. The other
checkout commands (`index`, `search`, name-only `symbol`, standalone
`tools graph`) do not use the resolver; they reach the gateway only when
`--project ID` is passed.

`amux memory search` and bound MCP `memory_search` use the same
gateway hybrid retrieval path as provider startup recall. Search retains the
existing 1.5 bound-project and 1.25 global score multipliers; other authorized
projects provide prior art without a scope multiplier. Explicit `--scope global`
searches only global memory. Rebuild uses the same corpus; models must already
be installed on the gateway. Search refreshes missing/stale projections once,
using those installed models and the request deadline, then reads a fresh
consistent snapshot. Concurrent writes that prevent readiness return an
explicit retry error. Search never drops projects or becomes keyword-only.

Search and context accept `--only` to narrow the authorized corpus and
`--no-project-boost` for flat scope scoring. `--graph-depth` defaults to one,
accepts zero to disable expansion, and caps traversal at two edges. Related
results come from verified current relationships in the same authorized
snapshot; opaque references stay unresolved. Graph expansion is advisory, as
in the pinned application: invalid or ambiguous graph data leaves text-ranked
results available. Results identify the relation and distance of added neighbors.

Native MCP `memory_search` and `memory_context` accept the same scope, type,
tag, graph-depth and scoring controls. Context keeps its five-result default;
search keeps ten. Both use the same request validation and retrieval path.

Managed task dispatch recalls against the original accepted prompt and stable
gateway project binding, with five results, a five-second deadline and a
10,000-byte UTF-8 output limit. It leaves the durable user message unchanged.
The same recall applies to an Amux-managed own conversation when it is bound to
a project. Managed startup runs no recall query; it only names the
`memory_search`, `memory_context` and `memory_get` tools for further lookup.
Independently launched Claude and Codex sessions get no Amux MCP server and no
automatic memory context; they can run `amux memory search`, `context` or `get`
explicitly. Retrieval failure preserves ordinary guidance and task dispatch.
It no longer launches the memory helper. Bound MCP search/store/get/update use gateway records, even
with the helper absent. Get resolves current full IDs and prefixes across
authorized scopes, reports ambiguous/missing inputs per item, and accepts
1–100 IDs per call. Duplicate aliases count the resolved record once. Mutation
preflight does not count as a read, and mutation errors retain conflict receipts.
These tools return native JSON records and receipts. Explicit global stores
retain the legacy `user` default and supported memory types.
Unbound MCP initializes without gateway configuration and loads credentials
only when a memory tool is called. Project-scoped operations require a unique
authenticated gateway project whose canonical remote matches the selected Git
checkout; missing or ambiguous bindings fail without guessing from a directory
name. Explicit global-scope operations and global bundles need no Git checkout.
Memory project discovery needs only gateway authentication and has no current
project marker when invoked unbound. Transfers to a project still require its
checkout binding.

Native MCP also exposes `memory_context`, `memory_recall`, `memory_forget`,
`memory_forget_query`, `memory_move`, `memory_copy`, `memory_prune`, and current
`memory_okf_get`, `memory_okf_list`, `memory_okf_graph`, and
`memory_okf_put`. They use the bound project or explicit global scope;
bundle URIs outside those scopes are rejected. Copy and prune default to
preview, as does OKF put. A single-record move requires an ID and its base
revision. A bulk move defaults to preview and requires the source scope revision; `apply=true`
moves the selected scope atomically. The CLI exposes this as
`amux memory move --all`, with `--apply` to execute the reviewed scope move.
Copy requires a source revision (or scope clock for bulk). `memory_forget_query`
returns a plan for up to five current matches; applying requires that exact
plan with `apply=true` and the same selected scope. The CLI provides the
equivalent `memory forget --query` preview and `--plan-file FILE --apply`.
Applying a plan does not search again. Forget physically deletes records;
single-record forget retains the existing `tombstoned` wire receipt for
compatibility. These tools do not expose WorkingContext, memory history, or
legacy local synchronization.

Legacy OKF-backed edits remain guarded when the stored envelope lacks the full
source snapshot needed to recompute its semantic hash. Import must restore
that metadata before complete structured-edit parity; neither a stale hash nor
the different OKF-codec hash may be written in its place. Other helper paths,
data migration and packaging retirement remain incomplete.
Legacy import validates each concept's selected current snapshot and its exact
source hash; it does not validate or retain noncurrent memory revisions.

Migration 54 adds aggregate access counters. Accepted gateway search results
and successful CLI/MCP gateway get responses count unique surfaced records after
serialization and wire-size checks. Listing, synchronization and mutation
preflight reads do not count. Counters do not change content revisions or
timestamps. Historical baselines remain unknown until reconciled. Pruning is
available for records with known aggregate baselines; preview is the default,
and physical deletion requires an explicit CLI `--apply` or MCP
`dry_run=false`. Legacy import and cleanup remain incomplete.

Native knowledge access uses shared gateway counters, separately from memory
records. Successful resource reads and graph lookups, indexed path/symbol reads,
grep matches, and returned knowledge search results contribute unique resource
accesses. Bookkeeping is best-effort and `AGENT_TOOLS_OBSERVE=off` disables it;
offline tools keep working. Cards show the aggregate or explicitly report it
unavailable, with unknown historical baselines identified rather than assumed
complete. The count-only storage keeps no source bodies or access-event history.

Importing knowledge access counts requires an authenticated destination project.
After its verified Git import, it imports access contributions under the
explicit source namespace, source project and source resource identity.
Repeated imports apply only increases over that source's previous contribution.
The receipt distinguishes completed Git files from acknowledged count batches;
an uncertain count response requires an explicit retry, not an automatic POST
retry. Source cleanup remains a separate verified step.

`amux tools session --peers` lists currently advertised enrolled worker sessions
for the bound or explicitly selected project across machines. `--json` returns
the gateway target records. Expired and unenrolled targets are excluded.
The bound MCP `task_agents` tool lists every machine that runs task agents for
the current project, busy machines included, with its providers and free
capacity.

The bound MCP `task_schedule` tool manages the project's scheduled tasks, the
same saved tasks as `amux schedule`: `add`, `list`, `update`, `pause`, `resume`,
`remove` and `runs`. `list` returns each schedule's full definition. `update`
changes the schedule with the given `name` in place: supply any of cron,
timezone, title, specification, labels and hostname, and every field left out
keeps its saved value. Supplied `labels` replace the saved set. `add` and
`update` take a `hostname` that limits the started tasks to one machine, and
`hostname: ""` on `update` returns the schedule to any machine. The task board marks
each task a schedule started with the schedule's name and the occurrence that
started it, and the desktop edits the same definition from the board's
schedule list and from a started task.

The bound MCP `logs` tool returns recent Amux logs for diagnosing Amux itself.
`source: "client"` reads the end of this machine's `~/.amux/client.log`;
`source: "server"` reads the gateway's newest log events from
`GET /v1/gateway-logs`. `lines` (default 100, at most 1000) and `contains` narrow
the result. The server keeps its newest 5,000 events in memory and logs every
request: a served request at debug, a refused one (4xx) as a warning with the
reason and code it answered, and a failure (5xx) as an error.

`amux memory copy --source-project SOURCE --target-project TARGET
--base-revision REV [MEMORY_ID]` creates fresh IDs and leaves the sources
unchanged. Without an ID it copies the visible source scope atomically; the
base revision then fences the source scope clock. With an ID it checks that
record's revision. Same-scope copies are supported. `--dry-run` validates the
selection and reports source IDs without saving copies or changing clocks.
Use `__global__` for the global scope. Inspect an uncertain result before
retrying; a fresh explicit copy creates new IDs again.

Copies start with zero accesses and newly derived current OKF descriptors,
without old verification or supersession state. Verified current source
metadata is retained. For plain imports edited since import, current content,
type and tags are authoritative; unverified old agent, source-file and condenser
metadata is left unset. Copy creates no history tables or deletion markers.

`amux memory okf get MEMORY_ID_OR_PREFIX` reads the current stored
document. Native `okf read`, `list`, and `index` accept an explicit bundle URI:
`okf+memory://project/ENCODED_PROJECT/` or `okf+memory://global/`. Read paths
include `/index.md`, `/memories/ID.md`, and the listed type/tag indexes. Plain
records remain listable without an invented OKF document. Reads are
non-counting and expose current data only.

`amux memory okf graph MEMORY_ID_OR_PREFIX` traverses current
relationships with direction, relation, depth and limit options. Resolved IDs
come from verified current snapshots and remain within the selected scope.
Unverified envelope references and missing targets remain unresolved. Canonical
gateway IDs and verified legacy aliases cannot silently override each other.
Memory URIs must name the selected project or global scope. History/log/diff
are excluded; Git and tasks retain their separate responsibilities.

`amux memory okf put --file DOCUMENT MEMORY_ID` replaces a current
structured document. A document stored without a verified snapshot, such as
one pushed by a sync client, gets its snapshot in the same write; if that
stored document cannot be carried over, the put stops with the recovery steps
and writes nothing. `--expect-revision N` checks its semantic revision;
the write also checks the fetched gateway revision. `--dry-run` validates the
same projection and size limits without writing. Sources and verifications
follow the supplied document; relationships from other producers survive.
New references resolve only against the selected scope, with unknown targets
left unresolved. A plain current record receives its first structured snapshot
atomically, preserving its gateway ID and access count. Use `new` as the operand
to create a document with a gateway-assigned ID; a supplied document ID is
rejected on this path. Preview assigns no new ID or scope clock. New and plain
records have no prior semantic revision, so `--expect-revision` is rejected.
`amux memory okf export --root ROOT DIRECTORY` writes current
documents and an index beneath an existing root, with no log or history file.
`--dry-run` checks the same existing-path collisions without writing; `--id`
selects records explicitly. Plain records receive an export-only projection
from their current body/type/tags, with no invented semantic revision. Stored
structured documents retain their bytes and embedded IDs; the receipt maps
each gateway filename ID to its embedded document ID. Default export excludes
superseded records; explicit selection can include them. Existing files and
escaping symlinks are rejected. Receipts also capture each gateway revision.

`amux memory okf import --root ROOT SOURCE` previews a single
document or an exported bundle. `--apply` writes only after all documents pass
preflight. Existing records require exact gateway UUID filenames; structured
documents must retain their verified source IDs and semantic revisions. Plain
records require `--baselines RECEIPT` from export, or an explicit UUID-to-gateway-
revision JSON map. Writes reject changes to the captured gateway revision.
`--new-ids` explicitly creates fresh records, preserving opaque relationship
references without remapping them. Repeating that option can create duplicates;
writes are not retried automatically. A partial failure returns receipts for
completed items and identifies the failed or uncertain item. Import reads
captured source bytes and never modifies or deletes the source bundle.

`amux memory prune` previews physical deletion of memories last
updated on the gateway more than 90 days ago, with a known aggregate access
count of zero. `--days` and `--access-count` change those thresholds; `--apply`
deletes. Unknown baselines and superseded records are excluded. Importing or
updating a memory starts a fresh age window. Eligibility and access counts are
checked in the same transaction as deletion; a prior preview does not freeze
access counts. No deleted bodies, IDs or per-memory markers are retained.

`amux memory enrich [MEMORY_ID...]` previews filling absent
titles, descriptions and structurally derived sources in verified current
snapshots. `--apply` checks each captured gateway revision before writing.
Authored values, verifications, relationships and opaque metadata survive;
repeating enrichment is a no-op. Superseded records and plain records without
a verified snapshot are reported as skipped. Partial failures return completed
item receipts, with no automatic retry. Global scope uses `--scope global`.

Every memory request carries its caller. A bound worker or bound MCP session
sends its native agent identity in the same `X-Agent-*` origin headers the task
tools use; a plain terminal on an enrolled device sends none and is the human
caller of that device. The gateway validates a write by a bound agent with the
same execution check as a task mutation: the session must be registered by the
calling enrolled machine and the exact instance must be live, so a stale
instance cannot write. A session that runs in a conversation also sends
`X-Agent-Conversation-Id` (the worker exports it as
`AMUX_AGENT_CONVERSATION_ID`), and the execution must then be that
conversation's current, unrevoked owner, as task tools require; a fleet chat
whose provider instance was rotated writes through it. The check runs again
inside the write transaction, so an execution that loses its conversation
after the request was admitted cannot commit. The writer is recorded in `source_agent_id`: the
agent ID that `agent_identity` reports, or `user` for the human caller, with
the machine name in `source_hostname`. A store, update, forget, OKF write,
copy, move, or an import that creates or changes a record, records its caller;
previews and unchanged retries record nothing. Reads carry the caller, record
nothing and are not subject to the write check. On an enrolled gateway every
request that names an instance is refused with 403 when that instance belongs
to another enrolled node; this existing rule now also covers memory and tools
reads sent with a binding copied from another machine. The gateway-backed `amux tools` commands
(`session --peers`, `comms list`, `patterns publish/check/use`, `sync`, and the
index, knowledge and OKF commands when they reach the gateway) attach the
caller the same way.

Memory `list` and `recall` accept `--agent` to match either that recorded
writer (`--agent <agent ID>`, or `--agent user`) or the descriptive agent in a
verified current snapshot or current plain-import metadata. Records written
before the gateway recorded callers have no `source_agent_id`, so they match
only by descriptive agent. Stale source metadata is ignored; conflicting
current sources produce an error. MCP `memory_store` records the session's
provider, such as `claude` or `codex`, as the descriptive agent when the call
names none.

Native `memory store` creates a fresh structured record and a known zero
access baseline in one transaction, including deterministic title, description
and source enrichment. Identical content stored twice receives distinct IDs,
as in the pinned memory application. The complete OKF document, including
metadata, is limited to 1 MiB; content is never truncated. Legacy push and
import retain their existing identity and unknown-baseline rules.

Writes remove obsolete body copies and stale descriptive/lifecycle claims from
recognized import receipts, retaining import identity, hashes, revisions, access
contributions and unknown fields. Current receipts remain intact. This cleanup
also prevents a later scope move from reviving stale annotations. It runs on
affected writes; it does not scan untouched records. Explicit edits, OKF puts,
scope moves and enrichment clear retained `content_raw`; copies and bootstrap
do not carry previous raw bodies forward. Unedited imports retain their exact
source representation for hash and retry verification until an edit invalidates
that receipt. No new memory body history is created.

`amux memory context QUERY` uses the same ranked retrieval and
filters as `memory search`, rendering scope-labeled text bounded to 10,000 UTF-8
bytes. Gateway errors are returned to the caller. Startup and per-turn recall
share this formatter, retain their five-result limit, and remain fail-soft.
List and recall hide verified current supersession, matching the pinned
default visibility policy; an exact-ID get remains available for cleanup.

## Pinned references

| Reference | Pinned release and artifact evidence | Source and license evidence |
|---|---|---|
| `agent-tools` | `nitecon/agent-tools` `v2.0.0`; release asset names and supported targets in [`packaging/bundled-tools.json`](../packaging/bundled-tools.json). The fetcher validates the release checksum file; this manifest does not inline individual checksums. | Apache-2.0 [`LICENSE`](https://github.com/nitecon/agent-tools/blob/v2.0.0/LICENSE). Annotated tag object `80ae028975c3bb5d074aa455a0d1861cb1bc54c7` points to source commit `755e19491aa10e9f1c15a5e63defdc8ba8e5674b`. Use the pinned release binary for parity, and inspect tagged source for release-specific contracts. |
| `memory` | `nitecon/agent-memory` `v1.13.11`; artifact filenames and SHA-256 values are pinned in [`packaging/bundled-tools.json`](../packaging/bundled-tools.json) for Linux x86_64, Windows x86_64, and macOS ARM64. | Apache-2.0 [`LICENSE`](https://github.com/nitecon/agent-memory/blob/v1.13.11/LICENSE). Annotated tag object `b8b609ba1ee7865f799fda8759a689377fd8ba89` points to source commit `230339f8ca54330a0ae800ca3b393f94096c6e9a`. Use the pinned release binary for parity. |

Read-only verification of `bin/agent-tools --version` and `bin/memory --version`
reported `2.0.0` and `1.13.11`. Their top-level `--help` output was also read;
the command inventory below reflects those binaries, checked against the
tagged source CLI definitions. The source checkouts have unrelated dirty
changes, so their mutable HEADs are not evidence of release behavior. Native
symbol/directory behavior and memory retrieval primitives include translated
Apache-2.0 code; changed files identify their source. Distribution combines the
project license with `packaging/third-party-licenses.txt`, retaining the native
parser/ignore dependencies' MIT notices. Every further copied grammar or model
artifact needs the same license and notice review. The semantic model/runtime and its
distributable license/size/platform support still need explicit verification
before choosing a native implementation.

## Current amux ownership and reusable APIs

At the initial inventory baseline, the twelve non-task MCP tools in
`mcp/bundled_catalog.go` were thin argv adapters to the bundled `agent-tools`
and `memory` executables. `bundledtools/` owns process discovery/launch and
startup recall. The package-ownership observation is a baseline, not a claim
about concurrent native implementation work; re-check the current tree before
using it as a completion status.

Amux already has useful native ownership to reuse:

- `gateway/gateway_memories.go`, `storage/gateway_memories.go`, and
  `gateway/client/` provide gateway-backed memory CRUD and synchronization
  transport. These are persistence/transport and authorization foundations;
  they are not a full memory domain/search implementation.
- `mcp/` and `cmd/` expose task and agent operations. Existing task, delegation,
  identity, project messaging/comms, artifacts, reviews, specifications,
  patterns, checkout management, and work submission should be reused by the
  corresponding adapters, not reimplemented in `tools/`.
- `worker/` and `desktop/wizards/startup/` deliver session guidance and recall through
  bundled helper execution. `docs/agent-instructions.md` documents current
  memory and code hints, but does not replace the helper skill/setup workflows.
- `storage/` contains durable task, artifact, review, specification, pattern,
  and memory records. Keep it CRUD-focused; parsing, retrieval, indexing,
  validation, domain orchestration, and import logic belong in `tools/` or
  `memory/` under the stated package boundaries.

The release helper formerly under `tools/` lives in `cmd/amux-release/`.

## Capability map

This table is the initial inventory baseline, not a live implementation status
report. Reconcile it with the current worktree before using statuses to plan or
close milestones.

| Reference capability | Current implementation / native equivalent | Intended owner and status |
|---|---|---|
| `tree`, `list`, `read`, `grep`, `sed`, `cp`, `mv`, `mkdir`, `rm` | At baseline MCP exposed only `code_read`; the other operations remained agent-tools CLI behavior. Amux has checkout/worktree resolution and policy to reuse. | `tools/` filesystem operations; baseline gap. Capture path, ignore, symlink, binary, bounds, preview/write, and error contracts. |
| `symbol`, `symbols`, `search`, `refs`, `imports`, `impls`, `index`, `summary` | At baseline MCP exposed `code_symbols`, `code_symbol`, and `code_search` through the helper. No native code parser/index package was identified in that baseline. | `tools/`; baseline gap. Index identity must include repository, checkout content/revision, parser version; verify cross-platform grammar/runtime and stale-index invalidation. |
| `doc outline`, `doc section` | At baseline MCP exposed `doc_outline` and `doc_section` through the helper; no native Markdown domain package was identified. | `tools/`; baseline gap. Reuse an existing Markdown dependency only after source-contract fixtures cover headings, boundaries, and positions. |
| `get`, `graph`, `okf validate/import/export` | At baseline MCP exposed `knowledge_get` and `knowledge_graph` through the helper; no native OKF domain package was identified. Source-backed OKF can be read from checkout. | `tools/`; baseline gap. File-backed graph should work disconnected; durable records/edges use gateway CRUD. Determine exact import/export and graph contracts. |
| `comms`, `session`, `artifacts`, `reviews`, `specs`, `patterns`, identity and hooks; retired `tasks` command | These CLI workflows are broader than MCP. The pinned `agent-tools tasks` command explicitly reports retirement and directs users to amux. Amux has gateway/client APIs and MCP routes for these domains. Production `cmd/main.go` does not register the historical task/worker CLI dispatch retained in `cmd/legacy_command_test.go`. | Reuse owning amux APIs; gateway/MCP foundations exist, but CLI workflow/schema and skill replacement remain unverified. Provider/session hooks need separate ownership and acceptance checks. |
| Memory `store`, `get`, `update`, `search` (the four memory MCP tools) | At baseline MCP adapters launched `memory`; gateway has CRUD, project scope, authorization and sync primitives. Search is not equivalent to the local hybrid engine. | `memory/` domain layer over gateway APIs; partially supported foundations at baseline, not native MCP implementation. Preserve IDs, revisions, tags, scope, tombstones, prefix ambiguity, error/output shape. |
| Memory `recall`, `forget`, `list`, project scope `move`/`copy` | Not in MCP catalog; available in memory CLI. Gateway record access/authorization can support portions; these workflows were not native in the baseline. | `memory/`; baseline gaps. Inventory exact defaults, filters, confirmation behavior, and project identity semantics. |
| Memory `context`, `working get/set/append/clear`, `hook` | Not in MCP catalog. `worker` startup guidance currently calls durable search via bundled memory; this is not working-context parity. | `memory/` plus thin CLI/MCP/provider adapters; missing native behavior. One retrieval path should power explicit search and startup recall, with bounded latency and fail-soft semantics. |
| Memory `okf validate/get/put/read/list/index/log/history/diff/graph/export/import` | Not in MCP catalog; gateway memory/OKF storage APIs exist in part. | `memory/` domain behavior and gateway CRUD; missing parity mapping. Inventory durable IDs, revisions, links, graph semantics and import/export formats before migrations. |
| Memory `push`, `pull` and sync/conflict workflows | Not exposed by amux MCP. Existing gateway memory push/pull transport and revisions/tombstones are reusable. | `memory/` orchestration over enrolled gateway APIs; partial transport foundation, end-to-end CLI parity and offline/conflict behavior unverified. |
| Memory `projects`, `enrich`, `prune`, `update`, `setup` and updater | CLI lists projects and counts, offers enrichment/maintenance, installer/setup generation for hooks/rules/skills, gateway config, and self-update commands. | Inventory list/count and `enrich`/`prune` effects and setup outputs for replacement guidance. Do not port helper self-updaters; amux owns its own update path. |
| Agent-tools `setup` rules/skill/perms/hooks/gateway and `update` | Existing amux agent instructions and provider setup are distinct and do not reproduce all legacy generated files or setup menus. | Retire/update shipped amux guidance after deciding the supported entry points. Changes to original app repos remain their owners' responsibility. Do not port agent-tools self-updater. |
| Agent-tools `validate`, `import`, `export` and helper data/index stores | These CLI/data operations are outside current MCP. | `tools/` for domain parsing; migration orchestration in owning runtime/CLI. Missing. Inventory durable knowledge separately from rebuildable indexes; design idempotent imports only after migration choices are discussed. |

## CLI and skill inventory from pinned binaries and tagged definitions

The agent-tools CLI includes filesystem commands (`tree`, `list`, `read`,
`grep`, `sed`, `cp`, `mv`, `mkdir`, `rm`), symbols/index/search (`symbol`,
`symbols`, `search`, `refs`, `imports`, `impls`, `index`, `summary`), documents
and knowledge (`doc`, `get`, `graph`, `okf`), workflow commands (`comms`,
`session`, `artifacts`, `reviews`, `specs`, `patterns`, `hook`), `setup`,
`init`, `serve`, `version`, and `update`. The pinned binary also lists `tasks`,
but its help identifies the command as retired and directs users to amux. The
memory CLI includes
`store`, `search`, `recall`, `forget`, `enrich`, `prune`, `context`, `get`,
`list`, `projects`, `move`, `copy`, `working`, `push`, `pull`, `hook`, `update`,
`setup`, and `okf`. `validate` is a subcommand of `okf`; version is exposed by
the global `--version` option. The command names and descriptions were checked
against the staged helper binaries reporting the pinned versions above. This
is not a substitute for capturing per-command argument help, stdout/stderr,
exit codes, effects, or execution fixtures.

A subsequent recursive inventory captured 153 command-help calls and two
version calls, with separate stdout, stderr and exit codes. All functional
command helps succeeded; 17 generated Clap `help --help` pseudo-command calls
exited with diagnostics. Executable hashes were unchanged before and after.
These read-only calls used a private home and state directories. They do not
establish workflow effects, clean setup behavior, or helper retirement. The
memory archive and extracted executable were independently verified. The tools
Linux archive was subsequently fetched from the pinned release and verified
against its release checksum file; its executable matched the inventoried
binary. The archive hash is `65983c31acf3e25f65c794f81f568e9101ba727caaac6089e5af73805ffcd11c`
and executable hash is `94b24685a61de807b949b2ead7436317aa46397459c4ed0101754769839736df`.
Archive and executable checksums identify different objects.

Memory source ships `skills/recall/SKILL.md` and `skills/remember/SKILL.md` plus
setup code for Codex/Claude rules, skills, and hooks. Agent-tools source also
has setup generation and hook/session integration. Exact installed skill and
hook files, configuration variants, trigger conditions, and startup timing
remain to be inventoried from clean installations. The pinned binaries and
their generated outputs, not mutable source checkouts, are the acceptance
reference. `update`/self-updater is retired from port scope because amux owns
packaging and updates.

## First native checkout tools: preflight and evidence

The immediate need is to keep file and Markdown reads working in task worktrees
without a helper process or a repository-directory index. `tools.Read`,
`tools.Outline`, and `tools.Section` share checkout file reading and heading
handling; CLI and MCP call those functions. There is no new parser dependency,
index schema, transport, or persistent cache for these three tools.

The pinned binary's Markdown contract ignores Setext headings, excludes fenced
headings, and selects the first ASCII-case-insensitive heading match. Native
fixtures preserve those behaviors, including CRLF handling and repeated
headings. Reference execution compares stdout, stderr, and error status from
isolated environments. CI enables it for the pinned binary on each platform.
The production-MCP test removes helper discovery, selects a checkout explicitly,
and verifies the three tools, literal filenames, CRLF ranges, and tool errors.
Bound MCP resolves missing filesystem targets through the composed native
knowledge corpus, using exact-URI priority and explicit ambiguity errors.
Existing filesystem targets keep native reads. CLI `tools read`, `tools doc
outline`, and `tools doc section` resolve missing paths as knowledge resources
in the selected checkout. Existing files require no gateway configuration,
including when `--project ID` is supplied. Without that flag, virtual reads
use the local checkout snapshot; with it, they use the bound gateway project.
Unbound MCP uses the same local snapshot without a helper.

Reads and file mutations preserve user path components during rebasing, so the
filesystem resolves a symlink followed by `..` in its original order. Pinned
fixtures cover source and destination paths, missing intermediate components,
recursive copies, directory removal and Markdown reads; recursive-copy safety
checks still resolve existing symlink ancestors. Windows rooted paths and
same-drive relative paths use the selected checkout's volume and directory.
Different-drive relative paths use the inherited per-drive directory, or the
drive root when no entry exists; malformed entries fail explicitly. Native and
pinned-helper Windows checks for this handling passed at `edad0f8` in
[cross-platform packaging CI](https://github.com/nitecon/amux/actions/runs/47701067638).
List, tree, summary,
grep and sed also preserve
selected targets and text output paths. Pinned fixtures cover parent and local
ignore rules, preview and write operations. Symbol extraction and explicitly
selected OKF bundles use the same path boundary, with pinned regressions for
symlink parents. Windows physical-target checks use
a metadata handle rather than Go's component-by-component symlink walk, so they
follow Win32 path normalization; drive, long and verbatim paths have dedicated
tests. The same CI run supplies actual Windows execution evidence for these
path contracts; Linux execution alone does not establish Windows behavior.

Selected-directory binding also preserves filesystem resolution before deriving
the checkout identity. Unix regressions cover symlink parents, missing path
components, an aliased `PWD`, and distinct Git origins. An actual MCP process
reads the selected target through a symlink-parent directory with helpers
absent. Existing ordinary-path UUID fixtures remain the identity contract.

## Native symbols and checkout index: preflight and evidence

The pinned Tree-sitter runtime and six grammar versions compile through the
official Go bindings. Generated grammar sources were compared with the pinned
Rust crate sources. The `tools` package owns extraction and directory walking;
`storage` only saves, loads, replaces, and deletes index snapshots. Gateway and
CLI adapters call those owners.

Gateway snapshots are scoped to the authenticated enrolled machine, or to the
authenticated principal for bearer clients. Caller-supplied owner scopes are
rejected. Bearer clients using the shared API key share that principal's
namespace; enrolled machine identity is needed for independent machine scopes.

The tools CLI keeps the short flags of the earlier agent-tools binary
(`list -s -a`, `tree -d -m`, `search -t -f -l`, `symbol -f -t`, `symbols -t`,
`graph -r -d -D -l`), grouped short flags, and attached values such as
`grep -C1`. `symbol` and `symbols` accept `--type KIND` with the displayed kind
(`fn`, `method`, `struct`, `interface`, `type`, ...). `knowledge get --json`
emits the resource, its direct edges and access count. An ambiguous name on
`refs`, `graph`, `imports`, `impls` or `knowledge get` lists the candidate URIs
to pass instead. `index --rebuild` is accepted and ignored because every index
is already a fresh snapshot.

`amux tools symbols FILE` runs local extraction. `amux tools index --project ID`
uses the selected directory and authenticated gateway configuration. Each
snapshot identifies project, canonical repository, checkout UUID, Git revision,
content fingerprint, parser version, and per-file content hashes. Source
positions are derived from the same bytes that are hashed. A real-Git/gateway
regression covers two different worktrees, uncommitted edits, nested files,
ignored files, rename/removal, retained data after worktree removal, and
cross-project writes. Native CLI symbol/file search and indexed name lookup
verify the stored snapshot against current checkout content before reading
positions. MCP `code_symbols` and `code_symbol` use native parsing. `code_symbol`
reads an explicit file directly; when `file` is omitted it searches the selected
checkout. Bound sessions publish the checkout index through the gateway;
unbound sessions build a fresh in-memory snapshot without inferring a gateway
project or invoking a helper. A production stdio regression with both helper
binaries absent covers conflicting worktrees, checkout edits, and the
current-checkout miss message. In gateway-bound MCP, `code_search` uses that
same fresh selected-checkout index for symbol (the default) and file searches
in repository-bound projects and explicitly selected ad hoc projects without a
canonical remote. Ad hoc indexing uses the exact selected directory as its
local identity and does not infer a repository binding. Local code-graph URIs
use Git's resolved origin as their public namespace when available, or the
canonical selected directory when the origin command fails or returns no value.
This display namespace is not an authorization binding; malformed nonempty
origins, cancellation, and oversized Git output remain errors. Windows local
graph URI spelling is covered by the pinned CI fixture but remains unverified
until that platform runs it. Bound and unbound knowledge and all searches use
the composed native current corpus described below. An unbound checkout may
read a verified tracked import's recorded destination scope as local data;
inconsistent import scopes are rejected and never become gateway authority.
CLI `index`, `search`, name-only `symbol` and standalone `tools graph` commands
use a fresh local snapshot when `--project` is omitted. Supplying a project
selects the authenticated gateway path; an explicitly empty project is rejected.
`knowledge get` and `knowledge graph` are selected differently: they resolve
the project as described under "Current native retrieval and peers" (explicit
`knowledge --project ID`, the bound worker, then the Amux-owned checkout). In
the composed view (no `--import-directory`) they use the gateway whenever that
succeeds, including with no flag inside a worker or an Amux-owned checkout,
and a local snapshot only when no project resolves. An explicitly empty
`--project` is rejected in either view. The checkout
fallback reads the current working directory, while `tools --directory PATH`
only selects the checkout whose knowledge is read, so running from an owned
checkout with `--directory` elsewhere still selects the owned checkout's
project. The
explicit `knowledge --import-directory` view reads only that local import
without constructing a gateway client. It uses the resolved project, whether
passed with `--project` or inferred from the bound worker or the Amux-owned
checkout, solely to check the import's recorded scope, and fails when they
differ. When no project resolves it reads the import's recorded scope as local
data.

MCP also exposes `build_index` and `search_symbols`; the latter
filters by exact symbol kind and file pattern before applying its limit.
`amux tools search --kind KIND` uses the same filter. `build_index` refreshes
the complete scoped native snapshot for either value of `rebuild`, without
deleting legacy data, and reports current file and symbol counts rather than
the helper's incremental and knowledge-producer statistics. MCP `find_files`
and CLI `amux tools find-files` inspect fresh checkout file metadata without a
gateway, with path pattern, exact extension, size and limit filters. These
operations retain native checkout traversal and MCP error conventions.

The CLI now requires a C compiler. A host-built static executable with the
native parser ran symbol extraction; the Docker build retains a static
executable and packages notices. Local Docker daemon access was denied, so
image execution is unverified. Parser execution passed the Linux, macOS ARM64,
and Windows Go suites; release packaging passed on Windows and macOS at
`5f61353`; all three packaging jobs and the shipped-updater upgrade checks passed.

## Native code relationships

`amux tools graph`, `refs`, `imports`, and `impls` traverse the selected
checkout's composed current snapshot. Canonical URIs and unambiguous names can
resolve authored, imported, synthesized and indexed resources. Get/graph apply
the pinned authority preference; same-tier matches remain ambiguous.
Gateway-bound MCP `knowledge_get` and `knowledge_graph` use this corpus even
when a helper is available. Unbound MCP retains helper routing.
The Amux alias accepts string or integer `depth` and `limit`, optional string
`direction` and `relation`, and null for each option; it returns text. The
standalone reference MCP uses numeric depth and limit and renders knowledge
results as JSON. These are distinct protocol envelopes.

Gateway-bound MCP `knowledge_refs` resolves a current resource and traverses incoming
and outgoing calls to depth one, including unresolved references, with a limit
of 100. It returns native graph text; the standalone reference returns a JSON
relationship array. Authored resources and name lookup use native resolution.

Public code URIs follow the pinned tool's origin spelling, including case and
the `.git` suffix, using Git's resolved origin URL (including `insteadOf`).
Credentials, query strings, and fragments are removed before rendering a URI.
Authorization still uses the canonical repository and selected checkout binding;
public URI spelling is not an authorization identity. Real-Git pinned fixtures
cover HTTPS, SSH, URL rewriting, and rejected repository bindings. This does not
rewrite stored resource IDs or add native indexing for non-repository projects.

The same syntax tree supplies symbols and raw call, import, inheritance, and
implementation sites. Resolution and traversal live in `tools/`; storage only
persists the per-file JSON alongside the existing owner-scoped snapshot. Parser
identity invalidates snapshots built before relationship extraction. Schema 52
adds a nullable relationship payload without backfilling historical positions.
An existing version-51 database retains both owner namespaces on repeated open.

Pinned v2.0.0 fixtures cover extraction in all seven supported language names,
resolved and ambiguous edges, literal parent-relative import paths, direction,
depth, limits, and unresolved references. Real-Git/gateway CLI tests cover all
four commands. A payload larger than 5 MiB verifies upload and retrieval through
the index-specific 64 MiB bounds; other gateway response bounds are unchanged.
Cross-platform execution of these new relationship fixtures remains a CI gate.

## Native file mutations and summaries

Native `amux tools cp`, `mv`, `mkdir`, and `rm` use the same checkout filesystem
implementation as the package APIs. Ordinary mutations retain the reference's
messages and effects. Copy deliberately rejects source aliases and recursive
destinations: the pinned helper truncates a file copied onto itself or a
hardlink. Empty mutation operands are rejected before filesystem changes; they
must not resolve to the selected checkout directory. Native summary reads
current checkout metadata without a stored-index
notice; it excludes file symlinks outside the selected checkout and counts
internal aliases deterministically. MCP now exposes native `tree`, `list`,
`file_ops`, and `project_summary`, using the separately shipped agent-tools
v2.0.0 names and typed arguments. They are additive to Amux's original twelve
tools and work without a gateway or either helper binary. A production stdio
test exercises actual mutations in the explicitly selected checkout, conflicting
environment directories, malformed arguments, and zero depth. Real operation
failures use Amux's `isError` convention; the standalone reference reports them
as ordinary text. This envelope difference is deliberate.
Explicitly selected ignored directories remain traversable while their
descendant ignore rules apply. Directory roots containing newlines are
rejected because they cannot be safely encoded in the ignore matcher.

Pinned-binary tests explicitly isolate `AGENT_TOOLS_STATE_DIR` as well as
HOME/XDG configuration. The helper otherwise may select its shared global
index even with a temporary home directory.

## Native text commands

`amux tools grep` supports checkout files, stdin, literal or regex matching,
context lines, ignore/include/exclude rules, counts, path modes and pagination.
`amux tools sed` previews replacements by default, writes only with `--write`,
and supports substitution expressions and read-only line selection. Preview and
write retain BOM and line endings. Writes check file identity, content drift,
and symlink targets before replacing the file atomically.

Selected pinned CLI and package fixtures compare output and exit codes,
including Unicode, literal comma globs, CRLF, binary files, no matches and
partial failures. Go's regexp syntax and Unicode behavior are the approved
native contract; the remaining Rust-engine-specific classes and boundary
semantics are not requirements. Pattern and replacement files are supported. The
reference defers stdin-sourced pattern and replacement payloads, and the native
flags report the same unsupported mode. Native MCP `grep` and `sed` call these
same implementations in the selected checkout, including preview/write and
pattern/replacement files. MCP does not consume stdin; no-match is a normal
result and partial failures retain output with `isError`. A helper-free stdio
fixture verifies two conflicting checkouts, CRLF writes, previews, and errors.
Go-regexp behavior must remain documented and tested before retiring the helper.

## Durable data and validation still required

Before cutover, snapshot and count local memory records, project/global scopes,
IDs, tags, revisions, links, tombstones, OKF resources,
graph edges, and derived indexes. Establish which data can be reconstructed
from checkout files and which requires an import. Existing gateway records are
not proof that installed local databases or indexes were migrated. Import
mapping, source selection, conflict handling, and rollback evidence are open.

For every capability above, a parity fixture still needs the pinned release
binary and the relevant amux adapter executed against equivalent isolated
state. Record tool discovery/schema, argument conversion, `isError`, content and ordering,
exit/error text, side effects, cancellation/bounds, and checkout/project scope.
For memory search, use a fixed corpus/model/configuration and compare result
IDs/rank order; verify inference/model license and Linux/macOS/Windows
packaging. For tools, test parser language coverage on supported targets and
two checkouts at different revisions. For CLI and skills, compare clean
install generated files and hook startup behavior. None of those execution or
cross-platform acceptance gates has been established by this inventory.

## Native project messaging over MCP

Gateway-bound MCP now exposes the existing message APIs directly:

| Legacy workflow | Native tool |
| --- | --- |
| comms send | `project_message_send` |
| comms recv | `project_messages_unread` |
| comms confirm | `project_message_confirm` |
| comms reply | `project_message_reply` |
| comms action | `project_message_action` |
| comms list | `project_messages_list` |
| comms resolve | `project_message_resolve` |
| comms whoami | Existing `agent_identity` |

These tools use the session's gateway project and full native origin, without
deriving a project from the checkout basename or accepting an agent-ID override.
They require a native gateway binding and remain available without helper
executables. Thread reading remains available through `project_message_thread`.
The gateway owns channel configuration; a bound session uses its existing
project rather than selecting a channel during first registration.

Writes retain the existing typed client's validated receipts and uncertain
outcome errors. They do not retry a send, reply or action automatically.
Omitted subjects use the gateway's first-line default; actions retain its
`[ACTION]` default prefix. Hostname defaults to the local machine, with explicit
empty hostname selecting the gateway's session-ID fallback. Event times accept
epoch milliseconds or RFC3339. Thread lists default to unresolved/50 and expose
offset for pagination. Confirmations are per session. Resolution marks the
supplied message: callers use the root message ID to resolve an inbox thread;
resolving a reply does not implicitly resolve its root.

Real internal-gateway and official MCP SDK tests cover helper-free operation,
project/session isolation, confirmations, author attribution, argument
validation and message receipts. Shipped MCP instructions mention message
tools when they are registered. This is not legacy CLI display parity, offline
CMUX peer discovery, or retirement of the remaining helper workflows. Artifact,
design-review, specification and pattern HTTP handlers still need their native
adapter and workflow acceptance work.

## Initial gateway-memory CLI slice

This section records the first CLI implementation and its validation scope.
The current behavior described above supersedes these initial limitations.

The current CLI now has `amux memory projects`, `list`, `get`, `store`, `update`,
and `forget`, plus the separate `memory models install/check` commands. Record
commands use the normal authenticated client configuration and gateway
project IDs; the project is resolved as described above unless the caller
chooses `--scope global`, which rejects `--project`. They emit JSON. IDs are
exact canonical gateway UUIDs, not legacy local IDs. `get` also accepts prefixes
of at least four characters and batches of up to 100 inputs, with explicit
misses and ambiguities; without `--project` or `--scope` it looks in every scope
the caller may read. With either flag that scope is searched first and decides
a prefix shared across scopes, and an ID or prefix missing there is then looked
up in the other readable scopes. `move` and `copy`
default an omitted `--source-project` or `--target-project` to the resolved
project. Listing
and prefix lookup follow revision pages; writes
use the existing push route and a fetched base revision. A stale update returns
a conflict result and nonzero status. `forget` physically deletes the current
row, client links and derived search data. There is no retained per-memory
deletion marker. A scope counter advances even when its last item is removed.
Listing buffers a complete snapshot and checks that scope counter across pages
before returning records. It retries one changed snapshot and returns an error
if the next pass also changes.
If a revision page exceeds the client's 5 MiB response limit, current-record
reads retry the same cursor with a smaller page. A single record that exceeds
the limit still produces an error; writes are not retried by this mechanism.
When records are updated, the existing provenance and source metadata are
carried forward; forwarded source metadata still identifies the stored origin,
not the CLI user as a new editor.

`amux memory projects` lists gateway project IDs, live memory counts, and latest
server revisions from the scope counters. A live count uses the same
definition of current as `list`: it leaves out tombstones and imported records
that a later memory superseded. A previously used scope can remain
with zero live records, without retaining deleted IDs or bodies. It omits
scopes that have never had memories. Unlike the legacy local command, it
does not include unsynced local or unscoped records, infer a project from the
current checkout, or mark a current project.

`amux memory okf get MEMORY_ID` (or `--scope global`) returns the
stored gateway OKF document snapshot verbatim for an exact gateway UUID. Its
embedded source ID, scope, and relationship references describe the producer's
snapshot and are not rewritten to gateway IDs. The envelope's semantic hash is
the producer's revision-snapshot hash, not the OKF codec hash or proof of the
document's origin. This does not provide the legacy getter's live local graph,
local IDs or paths, unsynced records, or offline access.

`amux memory rebuild-search` builds revision-checked FTS segments
and model-identified vectors for existing gateway records. Use `--scope global`
to select global records instead. Models must already be installed on the
gateway with `amux memory models install`; a rebuild never downloads them.
The explicit rebuild respects caller cancellation and commits complete
projections independently, so retrying after interruption preserves progress.
Its JSON receipt distinguishes indexed, already-current, and concurrently
changed records; conflicts require another rebuild before search can be ready.

`amux memory search QUERY` uses BM25 and semantic vector search,
RRF, optional reranking (default on), parsed OKF lifecycle metadata and scope
boosts. `--limit`, `--concept-type`, `--tag`, and `--rerank=false` select search
behavior. Missing/stale projections fail explicitly and require a rebuild;
embedding failures do not silently become keyword-only results. Reranker
failure retains RRF order. Search returns canonical records from the same
snapshot as the scores, and returns an explicit error if the response exceeds
the client wire limit. It searches only the selected gateway scope and does not
combine local-project stores or automatically include global records.

This slice does not implement offline memory state, local-database migration
or history, graph expansion, supersession/access-count history, or helper/MCP
retirement. The MCP memory tools still launch the pinned helper. The project
store defaults to `user`; global store requires explicit gateway type
(`global`, `preference`, or `user_preference`). The legacy mapping from global
user/reference memories to gateway global type is not yet implemented. Updating
document-backed content, type, or tags rewrites the stored OKF document in the
same revision-checked write; no-op updates write nothing. Project IDs select the
gateway route; a valid gateway credential may explicitly select another
existing project. Real gateway/SQLite tests cover pagination beyond 500
records, interleaved revisions and tombstones across pages, concurrent revision
conflicts, metadata retention, bad credentials, missing projects, and
document-backed edits.

`amux memory okf validate FILE|-` validates standalone memory OKF documents
without gateway configuration or models. It applies the pinned input and typed
metadata limits and emits the legacy-format diagnostic count. A pure normalized
renderer also accepts explicit canonical identity, semantic revision and scope.
Pinned fixtures cover unknown extensions, nested collections, block scalars,
floating-point values, CRLF bodies and retained relationship edges. It renders
only relationships supplied in the document; the legacy store can add edges
from persisted source relationships. Full record rendering, history import and
gateway-envelope hash ownership remain separate unfinished work. Validation and
normalization do not edit a stored record. The snapshot getter above prints the
stored document without normalization; legacy virtual-target and history reads
remain incomplete.

`amux tools okf validate PATH` and MCP `okf_validate` with an explicit `path`
validate an authored knowledge bundle without a gateway request, an index, or
helper execution. MCP startup still loads the normal client configuration. Both
use the same bundle loader and link diagnostics as the native knowledge foundation.
Pinned fixtures compare current and legacy/CRLF summaries, broken and unsafe
links, and missing/extra operand diagnostics. The CLI exits with status 2 for an
invalid bundle; MCP reports a tool error. Filesystem errors use the native loader's wording.

`amux tools okf export [PATH] --destination RELATIVE_PATH [--with-index]`
exports a source bundle, or without PATH exports the selected checkout's
current synthesized code concepts, locally unless `--project` is supplied.
The destination is
relative to that checkout; existing files are never overwritten. Metadata
values, document bodies and relative paths are preserved, with deterministic
frontmatter formatting; cosmetic YAML formatting may differ from the helper.
`amux tools okf import --project PROJECT PATH` previews copying an explicit
bundle into the selected repository checkout's `.agents/knowledge` root.
The preview lists each newly assigned checkout URI; `--apply` exclusively
creates the files after collision and Git ignore checks. Source bytes and
relative paths are preserved, and the operation does not commit or push.
This creates authored checkout knowledge rather than reproducing the helper's
index-only import; legacy database import retains its source URIs through its
separate workflow.

MCP `memory_okf_validate` validates an in-memory document through the same
`memory.ValidateOKF` implementation as `amux memory okf validate`. It needs no
gateway, model or helper beyond normal MCP startup configuration. Successful
results use the pinned validation text; invalid documents use the native MCP
`IsError` convention, while the pinned memory server returns ordinary XML
error text.

## Skill synchronization

Gateway-bound MCP exposes `sync_push`, `sync_pull`, `sync_list`, `sync_delete`
and `sync_all`; the same operations are available under `amux tools sync`.
The gateway skill catalog is a single global namespace. Skills use ZIP files;
commands and agents use UTF-8 Markdown. Pull writes to the selected directory
unless a destination is supplied. Sync all also reads and writes the current
user's `~/.agentic/agents` directory, falling back to `~/.claude/agents` when
the former is absent. It pushes changed local resources and pulls remote-only
names without deleting either side. Explicit pull can replace local files.
Archives are limited to the gateway's 2 MiB upload/download bound, 16 MiB
expanded content and 4096 entries; unsafe paths, archive symlinks and ambiguous
entries are rejected. Non-regular entries within a source skill are skipped.
An existing destination symlink is preserved when its target is within the
destination directory. A missing final target is created only when its parent
already exists inside that directory; cycles and escaping links are rejected.
Equivalent validated skill contents are treated as unchanged even when ZIP
encoding differs.

## Native artifact reads and comments over MCP

Gateway-bound sessions expose `artifact_list`, `artifact_get`,
`artifact_versions`, `artifact_diff`, `artifact_comments`,
`artifact_comment_add`, `artifact_comment_resolve`, and
`artifact_comment_reopen`. They use the bound project and native origin; comment
writes use the session ID for artifact attribution and report uncertain outcomes
without automatic retries. Artifact scope headers follow the existing gateway
contract and are caller claims, not server-issued entitlements. Antigravity
uses the existing `other` artifact-system category. Design-review, specification,
pattern workflows and legacy CLI rendering remain outside this slice.

## Native offline pattern files

`amux tools patterns validate --file FILE` and `amux tools patterns preview
--file FILE` inspect pattern files offline without gateway configuration. They
support JSON and YAML single patterns, arrays and catalogs, plus Markdown
catalogs with pattern-slug markers; extensionless files use YAML. Preview
supports the pinned metadata overrides, and retains categories in its local
output. The gateway pattern schema does not expose a separate categories field;
remote pattern operations encode categories in label markers.

## Native design reviews over MCP

Gateway-bound sessions expose `design_review_create`,
`design_review_start_round`, `design_review_contribute`,
`design_review_synthesize`, `design_review_state` and
`design_review_contributions`. These are artifact design-review workflows,
separate from task submission review. They use the bound project and native
origin and the existing artifact scope-claim contract. Responses expose the
server's actual replay state; a create is not deduplicated, and callers should
inspect the review before retrying an uncertain write. The existing server does
apply a newly supplied state even when the operation key replays an earlier
state-transition contribution. The existing server does
not establish participant membership or project ownership of every read-set
reference through these adapters. Legacy CLI rendering is not covered here.

## Native specification files over MCP

Gateway-bound sessions expose `spec_import`, `spec_version`, `spec_accept`,
`spec_manifest` and `spec_manifest_item`. Local manifest preparation lives in
`tools/`; relative source and body paths use the selected checkout, and explicit
absolute paths retain their existing meaning. Manifest references resolve from
the manifest's parent. JSON numbers are preserved, existing referenced file
bodies are embedded, and missing referenced files are skipped. Directory input
prefers manifest.yaml, then manifest.yml, then manifest.json. The client uses
the existing artifact mutation and provenance contract and does not retry
uncertain writes. These operations create authored specifications; they do not
import legacy tool databases. Legacy CLI rendering and task-generation/link
adapters remain separate work.

## Native remote patterns over MCP

Gateway-bound sessions expose `pattern_list`, `pattern_search`, `pattern_get`,
`pattern_create`, `pattern_update`, `pattern_delete`, `pattern_comments` and
`pattern_comment`. They use the existing global pattern gateway and the bound
native session for attribution. Categories use the pinned `category:` label
markers; they are shown separately from visible labels. As in the pinned update
command, a nonempty merged labels/categories input replaces the whole stored
label set, while an empty merged input leaves it unchanged. Category-only
queries fetch a superset and apply an exact category filter in `tools/` so
escaped characters cannot be lost to the gateway's label LIKE query. The raw
gateway API does not gain a separate categories field or category query here.
Writes do not retry automatically after uncertain outcomes.

## Native Amux skill release asset

The `amux-skill-<version>.tar.gz` release asset contains `amux/SKILL.md`. It is
separate from the portable installation archives and updater. Users can place
its `amux` directory in their agent's configured skill discovery location; the
release does not install or enable it in any profile.

## Native pattern catalogs and checkout associations

`pattern_publish` prepares a local JSON, YAML or Markdown catalog through
`tools/`, then creates or updates patterns by their declared slug. Confirmed
earlier outcomes remain in an error response if a later write fails. Only a
confirmed missing pattern permits creation; lookup failures stop publication.
Declared file authors are retained on creation while the request origin stays
bound to the session. YAML date-like scalars retain their source text in both
pattern files and specification manifests.

`pattern_use` resolves an ID or slug and records its canonical ID in the
selected checkout's `.patterns`, merging path associations. It verifies that
the associations survive parsing before writing the file. `pattern_check`
reads those associations and reports current, review or superseded patterns
from the gateway. These tools do not install provider rules or memory hooks.

The standalone CLI also provides `amux tools patterns publish --file FILE`,
`check`, and `use ID --path PATH` (repeat `--path` as needed). Publish accepts
the same title, slug, summary, label, category, version, state and author
overrides as preview. These commands return native JSON rather than the legacy
text rendering; an empty or missing `.patterns` file produces an empty array.
Confirmed results are emitted before an error if a later catalog write fails.
Standalone requests do not assert an agent session: the gateway uses `user`
as the default author unless the source supplies an author. They use the normal
client gateway configuration and the selected `--directory` checkout.

The native catalog CLI also exposes `list`, `search`, `get`, `create`,
`update`, `delete`, `comments`, and `comment` with human-readable output.
These operations use the configured home gateway and require a bound native
worker session; an explicit `--agent-id` must match that session. They do not
generate legacy agent identities or search multiple legacy gateway profiles.
Create and update read body files relative to the selected checkout, and
uncertain writes are not retried automatically.

## Gateway memory project inventory over MCP

Gateway-bound MCP `memory_projects` defaults to XML and marks the bound project
with `*`; that rendering includes live scopes only and sorts by live count.
`{"format":"json"}` returns project IDs, live counts, and scope revisions,
including scopes with zero live records, such as scopes retained after their
last record was deleted. The CLI `amux memory projects` returns this JSON
inventory. This lists gateway state: legacy local records that have not been
imported are absent, and the inventory does not infer legacy supersession
history. XML labels are escaped. An unbound MCP call needs gateway
authentication but no current-project marker.

## Native project communications CLI

The active source CLI workflow needs a native entry point alongside MCP.
This adapter reuses the typed message APIs and one shared event-time parser;
context and formatting policy stay in `tools/`, with no new storage or
registration state.

`amux tools comms` exposes `send`, `recv`, `confirm`, `reply`, `action`,
`list`, `resolve`, and `whoami` through the configured gateway. The project is
resolved as for memory: `comms --project ID`, the bound worker, then the
Amux-owned checkout.
Delivery and writes require the worker's native session and instance binding,
and an explicit `--agent-id` must match it. A bound worker cannot use another
project for those operations. Read-only `list` runs outside a worker with an explicit or checkout-resolved
project. `whoami` reports a missing binding without creating one.
The existing gateway project room replaces the legacy first-registration
`--channel` option; arbitrary legacy agent identity and channel overrides are
not supported. Metadata supports a local hostname default, explicit empty
hostname, and `--event-at` in epoch milliseconds or RFC3339. Uncertain writes
are not retried automatically. Resolving a reply resolves that reply; use the
root message ID to resolve the thread.
`whoami` reports the native project and session, plus the configured gateway
status and a redacted gateway URL; it does not derive a legacy canonical ident
from the checkout or contact the gateway.

## Native specifications CLI

The specifications workflow has native CLI access alongside MCP. `amux tools
specs` exposes `import`, `version`, `accept`, `manifest`, and `manifest-item`.
These commands reuse the five typed gateway operations and the `tools/` source
parser, including referenced file bodies and body overrides. The legacy
`generate-tasks` and `link-task` leaves are retired placeholders and are not
exposed.

Commands require the bound worker project and native agent session; explicit
project and agent arguments must match that binding. Mutations can supply an
actor display name, idempotency key, and workflow run ID. Output retains the
gateway's original validated response when formatting human-readable
provenance, chunking status, and data, preserving large integer values and
fields actually returned by the gateway. The existing gateway currently returns
HTTP 500 when an acceptance idempotency key conflicts with another version;
the CLI reports that response without retrying the mutation.

## Native design reviews CLI

`amux tools reviews` exposes `create`, `start-round`, `contribute`,
`synthesize`, `state`, and `contributions` through the existing gateway review
APIs. Commands use the bound native project and session, and support the
source body's file and read-set inputs, actor display name, and mutation
options. The human-readable output retains validated gateway fields and
numeric values. Read-set inputs accept any valid JSON; the gateway separately
requires a contribution dependency for pass 2 and synthesis, and treats a
null pass 1 read set as a request for its default. As with the existing gateway behavior, create is not
deduplicated and reusing a state mutation key can still apply a different
state. Inspect an uncertain outcome before retrying a write.

## Native artifacts CLI

`amux tools artifacts` exposes `list`, `get`, `versions`, `diff`, and
`comments ID list|add|resolve|reopen`; `comment ID` is an alias for adding a
comment. Reads and mutations use the selected native project and worker session,
with explicit project and agent IDs checked against that binding. Comment body
files use the selected checkout's path policy. Mutation output renders the
validated gateway provenance as received; inspect comments before retrying an
uncertain write.

The legacy `session --peers` capability reads validated session, surface, and
workspace data from the local CMUX gateway, rather than the gateway's
task-agent directory. The user resolved the target behavior as project-wide
peer discovery across enrolled machines; the native command is documented
above. In the pinned helper, `session-start` injects actor identity only;
`user-prompt-submit` adds actor identity, matching local knowledge, and gateway
pattern guidance. Those are distinct hook behaviors.

## Native automatic prompt context (candidate)

The current native worker candidate adds relevant active/latest gateway pattern
guidance and selected checkout knowledge to automatic bound prompts. Pattern
selection works independently; knowledge is read only from an authenticated
cached Git checkout index whose repository, checkout, parser, content, and HEAD
still match. Prompt handling never builds or publishes an index, so missing or
stale cache means no knowledge; `amux tools index` or explicit search makes the
index current. Retrieval shares a two-second best-effort budget and selects up
to five items per source. Knowledge rendering is capped at 2,000 bytes, with
320-character authored and 220-character derived excerpts and authority,
lifecycle, and trust labels. Pattern titles and slugs are capped at 160
characters and summaries at 320.

Prepared opaque knowledge URIs and pattern IDs are deduplicated using receipts
on original `user_message` events in the existing task conversation journal.
Like the pinned hook, this is at-most-once preparation, not proof that the
provider consumed the context: cancellation after journaling can omit that
context from later prompts. Receipts restore only for the same conversation, provider, stable worker, and
native session; the worker instance may rotate. They store no memory body or
version history and require no new storage tables. Fresh-provider history
strips the internal receipt, and the original user text is preserved. The
first provider prompt receives current execution and host identity; use
`agent_identity` for registered persona details. This candidate context is
separate from `memory.TurnRecall` and is not a release claim for v0.13.2.
# Native memory store source metadata

`amux memory store` accepts `--agent` (`-a`) and `--source-file` as descriptive
metadata, and the native MCP `memory_store` accepts the corresponding fields.
These values are preserved exactly in the current snapshot; the source file is
not read and the agent is not treated as an authenticated source identity.
For an empty or whitespace-only agent, the snapshot retains the value while
the valid OKF projection omits `generated.by`; the pinned helper instead
produces an invalid OKF document for that case. The OKF export format carries
nonblank `generated.by`, but has no source-file field and cannot preserve a
blank agent through export and reimport.
