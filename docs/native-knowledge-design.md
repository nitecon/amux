# Native Git-backed knowledge direction

**Status:** user decisions resolved; implementation and migration are not
complete. This document records the approved direction, not an implemented
storage or import design.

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

## Required acceptance

| Area | Evidence |
|---|---|
| Cross-machine access | Two enrolled machines and two checkouts for one project read the same authorized Git-backed knowledge; another project is visible only when explicitly authorized. |
| Import | Source and destination counts, IDs, metadata, bodies, edges, deletion state and access-count baselines reconcile. A stopped import resumes without duplicates or source mutation. |
| History | Imported records retain their source history in Git; checkouts can retrieve prior versions from Git without database history tables. |
| Active code view | Reindexing or deleting one checkout cannot remove project knowledge. Stale source positions are never presented as current. |
| Retrieval | Fixed fixtures verify bound-project, global and authorized other-project ranking, hybrid candidate order, visibility, graph behavior and access-count updates. |
| Cleanup | Legacy cleanup occurs only after import and rollback evidence pass. External cleanup is delegated to the owning project. |
