# Native Git-backed knowledge direction

**Status:** repository-knowledge import and current-view CLI are implemented;
full corpus search, MCP composition, source reconciliation and retirement
remain incomplete. No legacy installation has been cleaned up.

## Decisions

- Repository-backed authored and observed knowledge lives in project files and
  Git history. Do not add canonical resource, version, or history database
  tables. Preserve the original opaque resource identifiers and metadata in
  the Git-backed representation where possible.
- Git history is the durable version history. A checkout index is a derived,
  replaceable view of source positions and relationships for that exact
  checkout; it is not the owner of knowledge bodies or history.
- Retrieval ranks the bound project first, global memory second, then other
  projects only when the authenticated caller is authorized to read them.
  Enrolled sessions on different machines share the same authorized project
  corpus.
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

The current gateway memory record is a flat current-record store with revisions,
tombstones, provenance and optional OKF JSON. It is not yet the Git-backed
knowledge workflow. The existing `tools/` and `memory/` packages own parsing,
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

`amux --migrate tools` reads a standalone agent-knowledge schema-v2 SQLite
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

```sh
amux --migrate tools --source /path/to/export.sqlite --mapping /path/to/map.json
amux --migrate tools --source /path/to/export.sqlite --mapping /path/to/map.json \
  --backup /private/rollback/export.sqlite --apply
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

Without `--import-directory`, these commands use the selected checkout's
conventional `.agents/knowledge` authored bundle and its gateway checkout
binding. Imported mode preserves original URI/title/alias/external-ID lookup,
body and metadata; null-current rows remain inactive. These scoped views do
not yet replace whole-corpus mixed search or all legacy MCP knowledge behavior.
`cleanup_ready` remains false until full reconciliation and remaining workflows
pass.

## Required acceptance

| Area | Evidence |
|---|---|
| Cross-machine access | Two enrolled machines and two checkouts for one project read the same authorized Git-backed knowledge; another project is visible only when explicitly authorized. |
| Import | Source and destination counts, IDs, metadata, bodies, edges, deletion state and access-count baselines reconcile. A stopped import resumes without duplicates or source mutation. |
| History | Imported records retain their source history in Git; checkouts can retrieve prior versions from Git without database history tables. |
| Active code view | Reindexing or deleting one checkout cannot remove project knowledge. Stale source positions are never presented as current. |
| Retrieval | Fixed fixtures verify bound-project, global and authorized other-project ranking, hybrid candidate order, visibility, graph behavior and access-count updates. |
| Cleanup | Legacy cleanup occurs only after import and rollback evidence pass. External cleanup is delegated to the owning project. |
