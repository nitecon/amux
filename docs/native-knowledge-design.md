# Native Git-backed knowledge direction

**Status:** repository-knowledge import, composed checkout reads/graphs and
native full-text search are implemented. Source reconciliation, live knowledge
access tracking, remaining authoring workflows and retirement are incomplete.
No legacy installation has been cleaned up.

## Decisions

- Repository-backed authored and observed knowledge lives in project files and
  Git history. Do not add canonical resource, version, or history database
  tables. Preserve the original opaque resource identifiers and metadata in
  the Git-backed representation where possible.
- Git history is the durable version history. A checkout index is a derived,
  replaceable view of source positions and relationships for that exact
  checkout; it is not the owner of knowledge bodies or history.
- Retrieval boosts bound-project results by 1.5 and global memory by 1.25 over
  other projects, which are searched only when the authenticated caller is
  authorized to read them. The boost multiplies scores, so a stronger match
  from another project can rank above a bound-project result. Enrolled sessions
  on different machines share the same authorized project corpus.
- A resumable legacy import followed by cleanup is approved. Source data must
  remain unchanged until destination verification succeeds. Any mutation in an
  external project or source application is delegated to that project's owner.
- Working context belongs to the current task workflow and is excluded from
  memory and knowledge import.
- Aggregate access counts across enrolled devices are approved. This does not
  approve a new canonical resource/history table or determine the storage
  representation; reuse current persistence and CRUD boundaries.

## Ownership and current implementation

Memory has a separate purpose and storage path: durable explanations and
reusable know-how live in gateway memories. Source and work chronology live
in Git and tasks. The repository-knowledge import below never consumes memory
notes or their revision snapshots.

`storage.CodeIndexKey` scopes replaceable parser snapshots by gateway project,
authenticated owner scope, and checkout ID. Fingerprint, parser version and
per-file hashes validate that source positions match the selected checkout.
This remains appropriate for active code positions, symbols and extracted
relationships.

Gateway memories are separate current records with revision checks, provenance
and optional OKF JSON; removal physically deletes their rows and search data.
They are separate from Git-backed knowledge. The `tools/` and `memory/` packages own parsing,
projection, graph and ranking behavior; `storage/` remains CRUD-only. No
canonical knowledge database table is authorized or needed for the approved
direction.

## Import and view requirements

The importer must explicitly map each legacy project to an authorized Git-backed
Amux project. Legacy project identifiers may collide by repository basename;
never merge records based only on matching titles, content, URI, checkout path
or basename. Preserve source IDs where possible and stop for an explicit
resolution when an ID cannot be retained safely.

Import is resumable and idempotent. It must retain the legacy source unchanged
until the imported files and Git history are verified. Preserve opaque URIs,
origin and authority metadata, statuses, raw frontmatter and bodies, source and
verification data, relationships including unresolved endpoints, deletion
state, and legacy access-count baselines. Do not fabricate missing resources or
versions. Use Git commits as history; do not reconstruct the old version table
as a new database table. Keep derived FTS/vector data rebuildable and separate.

The frozen inventory of 303 local databases found 6,570 `okf-synth` resources,
339 `okf-observe` resources, 2,228 observation edges, 791 noncurrent version
rows, 3,203 resources with a NULL current-version pointer, and 3,087 resources
without versions. These are import reconciliation fixtures from that bounded
read-only scan, not proof of a complete or transactional fleet snapshot.

## Explicit Git import

The knowledge import API reads a standalone agent-knowledge schema-v2 SQLite
export. An explicit mapping selects one source project and one destination
Git checkout; global/private memory notes are outside this path. For example:

```json
{
  "source_namespace": "stable-installation-id",
  "source_project": "legacy-project-label",
  "destination_project": "gateway-project-ident",
  "checkout": "/path/to/clean/checkout",
  "directory": "knowledge/imported"
}
```

Preview validates source and mapping shape and reports counts without bodies;
`checkout_checked` remains false until apply inspects Git. Keep the source
export and backup outside the selected Git checkout so they do not make it
dirty. Apply requires a clean existing checkout, an unignored importer-owned
relative destination, and an independent verified rollback export. It uses the
operator's normal Git identity and hooks. It never pushes or resets the checkout.

Repository-authored OKF/docs/actor resources and durable `okf-observe`
observations are preserved. Rebuildable file/symbol resources and `okf-synth`
concepts are excluded with explicit counts; unknown origin combinations are
rejected. Opaque references to excluded resources remain in retained edges.
The old `local-derived` label alone does not establish that data is rebuildable.

Each retained source version changes the same resource's `current.json` and
`body.md` and becomes a Git commit. Source values retain their SQLite types,
including nulls, blobs and large integers. Final steps restore the source's
actual current pointer, including null/inactive records. Version history stays
in Git rather than a new database or parallel version directory. Source
chronology remains metadata; these commits record import steps using the
operator's current Git identity and time.
An importer-owned `.gitattributes` keeps these files' exact bytes across
checkouts with line-ending conversion enabled.

The committed manifest records source fingerprint, mapping and progress. An
identical rerun verifies files and resumes after the last committed step; a
completed identical import is a no-op. Dirty, edited or mismatching destinations
stop without resetting user changes. A failed commit may leave visible local
changes for the operator to reconcile. Post-commit hooks are followed by file
and cleanliness checks before success is reported.

The explicit current-view commands are:

```sh
amux tools --directory /path/to/checkout knowledge --project PROJECT \
  --import-directory knowledge/imported get RESOURCE_URI
amux tools --directory /path/to/checkout knowledge --project PROJECT \
  --import-directory knowledge/imported graph RESOURCE_URI
```

These examples pass `--project` deliberately: `/path/to/checkout` is an
arbitrary directory, and `--directory` selects the checkout to read without
selecting a project. Project selection follows explicit `--project`, the bound
worker (`AMUX_GATEWAY_PROJECT`), then the Amux-owned checkout containing the
current working directory. Run from a registered project checkout or managed
task worktree, `--project` can be omitted while `--import-directory` keeps the
commands in explicit imported mode:

```sh
amux tools knowledge --import-directory knowledge/imported get RESOURCE_URI
amux tools knowledge --import-directory knowledge/imported graph RESOURCE_URI
```

Omitting `--import-directory` is a separate choice that changes the mode, not
the project: the commands then read the composed view instead of the import.

```sh
amux tools knowledge get RESOURCE_URI
amux tools knowledge graph RESOURCE_URI
```

In the composed view, when a project resolves, `knowledge get` and
`knowledge graph` read through the gateway; when none resolves they read a
fresh local snapshot of the selected checkout.

Without `--import-directory`, these commands compose the selected checkout's
authored `.agents/knowledge` bundle, tracked imports, Markdown, synthesized
concepts, and indexed code resources, using the gateway checkout binding when a
project resolves.
With `--import-directory`, they read only that local import and never contact
the gateway. A resolved project, whether passed with `--project` or inferred
from the bound worker or the current working directory, is used only to check
the import's recorded scope; a mismatch fails. When no project resolves, the
import's recorded scope is read as local data.
Explicit imported mode therefore remains available without gateway access and preserves
original URI/title/alias/external-ID lookup, body and metadata. Null-current
rows remain available for lookup and graph references; they have no readable
document or searchable current segments.
`cleanup_ready` remains false until full reconciliation and remaining workflows
pass.

## Composed current checkout

Bound MCP `knowledge_get`, `knowledge_graph`, and all `code_search` modes use
native tools even when a helper binary is available. Missing-path `code_read`,
`doc_outline` and `doc_section` can resolve knowledge resources; an existing
checkout file takes precedence. Public CLI graph, references, imports and
implementation queries use the same current corpus.

Default import discovery inspects tracked manifests, including hidden paths.
Staged format data, an existing valid HEAD marker and retained typed resource
files identify imports; damaged recognized manifests fail explicitly. Ordinary
manifest files remain unrelated. Git observations ignore inherited directory,
worktree and index overrides. Explicit roots still permit intentional offline
selection. No history scan or general filesystem crawler is used.

The snapshot fences checkout identity and indexed source hashes. It retains
exact authored frontmatter and typed imported metadata. Current verifier and
external-link resources follow the pinned producers, including coalescing
existing referenced identities while preserving their current document and
edges. Unrelated duplicate imported canonical URIs remain errors.

Get and graph prefer repository authority, then gateway authority, then other
resources, and reject remaining same-tier ambiguity within the pinned candidate
limit. Virtual document reads give an exact canonical URI priority and reject
other ambiguous matches. Cards include available lifecycle, verification,
tags, source location and relationships. Captured imported access totals are
labeled as imported; live native knowledge access counts are unavailable.
Memory access counters remain separate. No new durable counter storage is
implemented by this change.

## Native current-corpus search

`amux tools --directory CHECKOUT search --project PROJECT --type knowledge QUERY`
searches current knowledge; `--type all` also appends symbol and file results.
Namespace, kind, status, origin, file, language and relation filters retain
their pinned meaning, including explicitly empty filter values.

The domain package supplies current segments to a temporary in-memory SQLite
FTS5 index. Storage only saves and queries rows and returns raw SQLite scores;
segmentation, filtering and ranking remain in `tools/`. Imported current
segments are retained exactly, including text that differs from the stored
body. A code-file body alone does not invent searchable segments. Search uses
raw MATCH syntax and errors, the pinned default tokenizer, one best segment
per resource, and authority/status/BM25/URI ordering. Filters do not alter
corpus-wide scoring statistics. Mixed search uses the same checkout snapshot
for all result groups.

Only current content contributes to statistics; obsolete database versions
are not indexed to reproduce historical BM25 statistics. Git owns that history.
This adds no canonical resource/version/history database tables or migrations.

## Required acceptance

| Area | Evidence |
|---|---|
| Cross-machine access | Two enrolled machines and two checkouts for one project read the same authorized Git-backed knowledge; another project is visible only when explicitly authorized. |
| Import | Source and destination counts, IDs, metadata, bodies, edges, deletion state and access-count baselines reconcile. A stopped import resumes without duplicates or source mutation. |
| History | Imported records retain their source history in Git; checkouts can retrieve prior versions from Git without database history tables. |
| Active code view | Reindexing or deleting one checkout cannot remove project knowledge. Stale source positions are never presented as current. |
| Retrieval | Fixed fixtures verify bound-project, global and authorized other-project ranking, hybrid candidate order, visibility, graph behavior and access-count updates. |
| Cleanup | Legacy cleanup occurs only after import and rollback evidence pass. External cleanup is delegated to the owning project. |
