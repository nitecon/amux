# Native memory retrieval and migration design notes

These notes compare agent-memory `v1.13.11`
(`b8b609ba1ee7865f799fda8759a689377fd8ba89`) with amux's memory and gateway
implementation. They describe the current inference backend, remaining
retrieval work and migration questions. On 2026-12-06 the user approved the
three derived search tables and native retrieval for existing amux records.
On 2026-12-07 the user also approved resumable legacy import followed by
cleanup, aggregate access counts across enrolled devices, and the retrieval
scope order below. The current retrieval and access-count implementation is
described below; legacy import and Git-backed knowledge remain incomplete.

## Current decisions

- Memory is independent of source code and Git/task history. Keep durable
  explanations, decisions and reusable know-how here; use tasks and Git for
  work chronology, code versions and changes. Do not import legacy memory
  revisions into searchable memory or Git. Internal CAS revisions and import
  retry stamps are bookkeeping, not a memory history feature.
- Boost bound-project results by 1.5 and global memory by 1.25 over other
  projects, which are searched only when the authenticated caller is authorized
  to read them. The boost multiplies scores, so a stronger match from another
  project can rank above a bound-project result. Enrolled sessions across
  machines share the same project corpus.
- Aggregate access counts across enrolled devices. Import and new retrieval
  activity must preserve/update that aggregate without changing record content
  revisions.
- Working context is task-owned and is not part of memory migration.
- Repository source and authored knowledge use Git history. Memories have no
  Git storage or history feature. Do not add canonical resource, version, or
  history database tables. The three approved FTS/vector tables remain derived
  search data, not canonical history.
- Legacy import is resumable and idempotent. Keep its source unchanged until
  verification succeeds; delegate any external-project mutation or cleanup to
  that project's owner.
- Removed memories are physically deleted, together with their derived search
  data and client links. Do not retain per-memory deletion markers or deleted
  bodies. Moves preserve one live ID in the destination scope. A per-scope
  counter records synchronization progress without recording deleted IDs or
  content; it is bookkeeping, not recalled knowledge.

## Deletion and synchronization

Deleting a memory requires its current revision. A stale update naming an
absent gateway ID, or a previous revision with a missing client link, is rejected
rather than treated as a create. Pull can report which caller-supplied known IDs
are absent from the requested scope; this response is computed from current
rows and is not a stored deletion ledger.

Native current-record reads reconcile a complete scope snapshot. They compare
the scope counter across pages before exposing results, retry one changed
snapshot, and return an error if the second pass also changes. Removing the last
row still advances the counter, so an empty page can advance a sync cursor.
Import verification also rejects a scope that changes between its pages.

Physical deletion cannot identify a later authorized create that omits its old
identity, or an explicit fresh import of an old export. Operators must reconcile
source deletions before import and retire stale sources after verified migration.
No hidden per-ID ban list is retained to infer those cases.

## Current record operations

`amux memory move --source-project SOURCE --target-project TARGET
--base-revision REVISION MEMORY_ID` moves one current gateway ID atomically.
Use `__global__` for the global scope. Both scope counters advance; access counts
remain with the same live ID, and source client links and derived search data
are cleared. A stale source revision is a conflict. Repeating a request whose
ID is already in the requested destination reports `already_moved` without
another write; an absent ID or a third scope is an error.

Structured moves require a verified complete current snapshot. They preserve
supersession and opaque source metadata, clear verification and add the source
snapshot's canonical alias using the existing format. Source IDs can differ
from the gateway ID. There is one current state and no old-scope deletion row.

Managed worker dispatch retrieves bounded memory context using the original
accepted prompt and bound project. It appends at most five results and 10,000
UTF-8 bytes to the provider input, with a five-second retrieval deadline.
Retrieval failures do not block the task; cancellation prevents provider dispatch.
A failed or timed-out retrieval is recorded in the conversation as a `state`
event with status `memory_recall_failed`, so a turn that ran without memory is
visible. The warm gateway search target is 2.5 seconds, half of the five-second
deadline; production measurement is tracked separately in task
`01a26248-ce63-7940-a564-c3cdc762074f`. The gateway caches derived search state
in process per record, reusing it while that record's stored fields are unchanged.
Project searches also cache graph edges for the full current corpus: an unchanged
corpus key reuses those edges, while a cache miss rebuilds them from the whole
current corpus. Global graph expansion bypasses this graph cache and derives
edges from the current global corpus.
The durable user message stays unchanged. Recovery can perform recall again for
a new dispatch attempt; this is not an exactly-once access-count guarantee.

This per-turn recall is the only automatic memory context. It applies to every
Amux-managed turn with a bound project, including an Amux-managed own
conversation; an unbound conversation gets none. Managed startup performs no
fixed-query recall. It supplies lookup guidance only: when memory tools are
registered, the session is told to use `memory_search`, `memory_context` for a
short digest and `memory_get` for a full record. Claude receives this as MCP
server instructions and Codex as developer instructions; a Codex configuration
that already sets developer instructions is kept and receives no Amux guidance.

Amux serves its MCP tools only to providers it launches. A Claude or Codex
session started independently of Amux gets no Amux MCP server, startup guidance
or automatic memory context. There, memory is available only through explicit
`amux memory` commands such as `search`, `context` and `get`, with the project
selected as those commands require.

`amux memory get` accepts one to 100 IDs or prefixes of at least four
characters. Without `--project` or `--scope` it looks in every scope the caller
is authorized to read and needs no resolvable project. With either flag the
selected scope is preferred: it is searched first and decides a prefix shared
across scopes, and an ID or prefix missing there is then looked up in the
other readable scopes. `--scope project` without `--project` resolves the
project from the bound worker or the Amux-owned checkout; `--scope global`
rejects `--project`. A single
canonical ID found in the preferred scope keeps the direct counted GET and
existing JSON record shape.
A unique single prefix also emits a record; batches emit ordered per-input
results with explicit misses and ambiguities. Repeated aliases count one read.
Valid-length lookup misses do not fail the batch; invalid short inputs and
transport failures return errors. Bound MCP lookup likewise resolves IDs
across the caller's authorized scopes.

`amux memory recall` and `list` support `--memory-type`, all requested
comma-separated `--tags`, and `--limit`. Recall defaults to ten records; list
remains unbounded by default, and zero means all. Both order by canonical update
time with an ID tie breaker, and neither increments access counts. They read
one scope: the project given by `--project`, otherwise the bound worker's
project, otherwise the project of the Amux-owned checkout containing the
working directory; from any other directory they fail and name these options.
`--scope global` reads the global scope instead and rejects `--project`. The
legacy `--agent` filter remains unavailable until its
descriptive source field is mapped separately from gateway source attribution.

Imported structured memories can be edited when their complete current
snapshot matches the canonical record and OKF envelope. The write carries the
updated content, tags, type, OKF and current metadata under one revision check.
The existing snapshot hash protocol is retained, including exact serialization;
unknown unsupported typed fields are rejected instead of dropped. No-op edits
preserve verification. Semantic changes clear verification and supersession,
while source metadata, citations and relationships remain intact. A stale write
returns a conflict without a blind retry. An update to a structured record lacking a matching
current snapshot rebuilds the snapshot from the stored content, type and tags,
carrying over the stored document's type, descriptive metadata, sources and
relationships. If that document cannot be converted in full, the update fails
before writing and names the calls to use instead. The CLI
and MCP `memory_update` share this path and accept any of content, type and
tags.

This keeps a single current semantic state, with original import receipts for
reconciliation; there is no memory history API or Git storage. Agent-facing
MCP get/search omit recognized internal receipts while retaining current
content, OKF and user provenance. Raw authenticated gateway and CLI record
reads retain that bookkeeping for import verification and guarded writes.

## Current-record import

`amux --migrate memory` reads a standalone agent-memory v13 SQLite export.
It does not read a live database with a nonempty WAL, migrate shared working
context, publish a release, or clean up the source installation. Historical
memory snapshots remain in the separate rollback export and never become
search results. Source code and repository knowledge have their own Git path.

Supply explicit mappings; local project labels, paths, source sync endpoints
and old sync IDs are never treated as destination authority. For example:

```json
{
  "source_namespace": "stable-device-installation-id",
  "projects": [
    {"source": "old-project-label", "destination": "gateway-project-ident"},
    {"source": "__global__", "destination": "__global__"},
    {"source": null, "destination": "explicit-unscoped-destination"}
  ],
  "records": {
    "legacy-memory-uuid": {
      "gateway_id": "verified-current-gateway-uuid",
      "base_revision": 123
    }
  }
}
```

Replace the example UUIDs with canonical UUIDs or omit `records` when there
are no verified existing mappings. Every present source project value needs
an exact mapping. A basename match is insufficient. Source namespace identifies
one installation across repeated exports; do not invent a new namespace on
each retry or reuse it for an independent installation.

```sh
amux --migrate memory --source /path/to/export.sqlite --mapping /path/to/map.json
amux --migrate memory --source /path/to/export.sqlite --mapping /path/to/map.json \
  --backup /private/rollback/export.sqlite --apply
```

Preview verifies the source and prints scope counts and planned identity
mappings without gateway access or memory content.
For approved removals, add `excluded_ids` to the mapping as an array of exact
source UUIDs and remove those UUIDs from `records`. Preview lists the excluded
identities separately. Unknown, duplicate, or simultaneously mapped exclusions
are rejected. Exclusions do not delete destination records: perform reviewed,
revision-checked deletions separately. Keep the same exclusions on every retry
so discarded source memories cannot be recreated.
Planning stops if a retained current row has a deleted sync identity, a pending
deletion, or a concept tombstone. Reconcile that source identity first; an audit
copy must not become a new live memory during migration. An explicitly excluded
source row is omitted without editing the frozen source or its deletion state.
Apply first preserves an independent, hash-verified rollback copy, then uses
the configured authenticated gateway. Each batch is submitted once and checked
through non-counting pull. Conflicts, changed destinations and uncertain
transport outcomes stop the run and preserve partial receipts. Rerun the same
namespace and mappings to reconcile already imported records without duplicating
their access contributions. No content-based merging or blind overwrite occurs.
Access baselines stay unknown until all relevant device contributions have
been accounted for, so these imports do not enable destructive pruning.

The response deliberately reports `cleanup_ready: false`: this command verifies
current records only. Source tombstones, sync metadata and older snapshots are
retained in the rollback export for reconciliation; complete legacy retirement
requires those checks and the remaining workflows before owner-led cleanup.

## Existing sync identity must be reconciled before import

A read-only SQLite transaction on 2026-12-06 at 16:06 UTC observed 3,159
current source memories and 2,971 sync links. All linked local IDs differ from
their gateway IDs; 188 current records have no sync link. No link lacks its
local current record, no linked project differs from that record's project,
and no project has duplicate linked gateway IDs. Seven links retain a deleted
flag although their local current rows still exist. These flags and mappings
must be retained and reconciled rather than blindly importing current rows.

The source's recorded sync endpoint differs from the effective configured
native client's endpoint. That does not prove whether they represent different
gateways or aliases for one gateway. The audit stopped before gateway record
queries rather than treating those links as authorized destination mappings;
it did not contact the source endpoint with native client credentials. No
source or destination records were changed. Before import, verify endpoint
identity and explicit project/ID mappings, then compare current records,
hashes and deletion state. Equal aggregate counts cannot establish
that memories were transferred.

The metadata-only audit and SQL are local under
`target/native-memory-reconcile/` and `target/native-gateway-inventory/`.
An earlier immutable read was invalidated when its surrounding source digests
changed. The figures above come from a subsequent normal read-only transaction
and do not reuse that invalid observation. No bodies, individual IDs, endpoint
values, hashes or credentials were exported.

A later diagnostic at 16:55 UTC queried only the configured authenticated native
gateway and compared source links in the 32 exact-label matching scopes. All
scope revisions stayed unchanged during the read. Of 2,971 linked gateway IDs,
2,646 were present and 325 absent; 72 present records differed from the last-sync
hash and five had a different deletion flag. Another 188 current source records
have no sync link and were not reconciled by this comparison. The diagnostic did
not contact the source endpoint or infer approved project/ID mappings. Until
endpoint identity is verified, differing revision counters cannot establish
which record is newer. These figures do not verify current source bodies,
revision history, or import completeness. The separate diagnostic receipt is
`target/native-memory-reconcile/diagnostic-evidence.json`; no data was written.

## Smallest faithful retrieval path

The pinned search path is genuinely hybrid. It runs SQLite FTS5 BM25 over
derived OKF text segments, embeds the query, cosine-ranks stored vectors,
reciprocally-rank-fuses both lists (`k=60`), overfetches `max(limit, 3*limit)`,
then by default reranks candidates with a cross-encoder. After reranking it
adds bounded graph neighbors (optional depth, maximum 2), downranks stale
concepts by `0.9`, applies project/global scope multipliers, sorts, truncates,
and increments access counts. Retrieval drops superseded memories and
deprecated concepts. The lexical index segments long Markdown by heading
paths (1200-character short-body threshold, 1600-character chunks, at most 64
segments); each searchable segment includes title, description, type, tags,
heading path, and body. This behavior is in the pinned `memory/src/search/`
sources and must not be replaced with substring or keyword-only search.

Smallest implementation path in amux:

1. Put the retrieval decisions and deterministic ranking code in `memory/`:
   segment projection, FTS query preparation, cosine ranking, RRF, lifecycle and
   scope filters, optional cross-encoder rerank, graph expansion, and access
   updates. Keep one retrieval entry point shared by explicit search and
   provider startup recall.
2. Keep canonical records and derived search data in the gateway SQLite
   database. Have `memory/` derive/update FTS rows and model-versioned vectors
   when canonical content or OKF metadata changes. `storage/` should expose
   CRUD and guarded atomic writes for these derived rows; it should not choose
   rank policy or construct embeddings.
3. Search the authorized corpus with boosted scores for the bound project
   (1.5) and global memory (1.25) over other explicitly authorized projects.
   Results from different scopes can interleave. Do not infer
   authorization from a local legacy project identifier.
4. Preserve failure semantics: lexical candidates can remain usable if FTS
   query syntax is bad, cross-encoder failure falls back to RRF scores, and
   startup recall is bounded and fail-soft. A semantic embedding failure must
   not silently become keyword-only search; return a clear failure for
   explicit search and suppress/fallback only according to the established
   startup contract.
5. Prove parity on a fixed database, model files, query set, and settings.
   Compare IDs and order, not only scores. Include lexical-only, semantic-only,
   ties, stale/deprecated/superseded records, project/global boosts, graph
   neighbors, and absent/offline models.

The pinned default is `all-MiniLM-L6-v2` (384-dimensional,
`Qdrant/all-MiniLM-L6-v2-onnx`) via `fastembed` 4.9.1; candidate
reranking defaults on and uses the fastembed `JINARerankerV1TurboEn` model.
`MEMORY_RERANK=0/false/off/no/n` disables it, while reranker initialization or
execution failure leaves RRF ordering in place. The model cache is separate
from the database. Both models are downloaded on first use by the pinned
implementation; there is no model payload in amux's bundled helper manifest.
Model identity must be stored with vectors so a future model change invalidates
and rebuilds derived vectors instead of mixing vector spaces.

## Inference backend and remaining work

[`memory/inference.go`](../memory/inference.go) provides `OpenInference`,
`Embed`, `Rerank`, and `Close`, using `onnxruntime_go` v1.11.0, ONNX Runtime
1.18.1 and `sugarme/tokenizer` v0.3.0. The caller supplies fully formatted
reranking documents; results are sigmoid scores in input order. It verifies
files under `$HOME/.amux/inference` against the embedded manifest. An explicit
`InstallInferenceAssets` operation provisions missing files; initialization
never downloads automatically. The asset layout, hashes, and licenses are
detailed in [the inference proof](native-inference-proof.md).

The backend holds one active process-global ONNX environment, serializes its
calls, and limits each session to two intra-op threads and one inter-op thread.
Contexts can cancel asset verification and waiting, and are checked around
inference. An in-flight native call cannot be interrupted, and `Close` waits
for it. Linux static executables are rejected before runtime loading.

The original isolated proof passed Linux x86_64, macOS ARM64 and Windows x86_64
CI, including actual offline Linux scratch Docker execution, at `f024f15`.
The backend passed fixture and packaging CI on all three OSes, including the
isolated offline scratch image, at `5fc1ca3`. Its Linux vectors
match the three pinned reference fixtures exactly. Jina numerical values are
candidate baselines, while an independently captured boosted ordering matches;
neither establishes complete retrieval parity. Actual macOS 12 execution and
clean Windows VC runtime behavior remain unverified. The product minimum is
still macOS 12.

`amux memory models install` explicitly provisions the verified assets, and
`amux memory models check` exercises both models without downloading. The
production scratch image uses a matched dynamic runtime; its actual offline
image check and all three platform inference jobs passed at `6de6253`
(CI run `47647070853`). Search, startup recall and MCP retrieval wiring remain
incomplete, and there is no local offline memory datastore yet.
The reference preserves pre-rerank ordering when both scope boosts are disabled;
native retrieval primitives retain that behavior. Broader tokenizer, reranker,
and end-to-end retrieval tests remain required.

## Existing amux gateway boundary

`memory/graph.go` implements the pinned search-neighbor expansion over a
caller-supplied authorized edge projection and record metadata. It preserves
outgoing/incoming ordering, per-path cycles, first-path selection, relation
factors and two-hop decay. Neighbors use the same visibility predicate as text
results; stale penalties and scope boosts remain a later, single stage. The
function retains at most twelve ordered edges per node and direction, but
scans every supplied edge, so its caller must bound the input projection.

Unit tests cover traversal limits, ordering, hidden transit nodes, and scoring.
An isolated pinned-binary fixture also matches neighbor IDs, order, relation
and distance; the CLI does not expose numeric graph scores for that comparison.
This is an algorithm foundation, not live retrieval: current gateway records
do not provide the required durable resolved-edge view. Schema, authorization,
target resolution and import mapping remain separate integration gates.

Reusable server infrastructure is already present:

- [`storage/gateway_memories.go`](../storage/gateway_memories.go) stores
  canonical gateway records with UUID, project ident, per-project server
  revision, content/type/tags, content SHA-256, optional concept hash and OKF
  JSON, provenance/source fields, client timestamps, and tombstone time. It
  has project/revision, update, content-hash, and type indexes. Its list query
  is deterministic `updated_at DESC, server_revision DESC` with type/tag/text
  filters and bounded limits; its text `q` is `LIKE`, not BM25.
- [`gateway/gateway_memories.go`](../gateway/gateway_memories.go) exposes
  authenticated list, push, pull, project discovery, and OKF capability routes.
  The route checks project existence and strips OKF fields unless the client
  requests the advertised `okf-markdown-v1` capability.
- [`memory/push.go`](../memory/push.go) owns memory-type/scope validation,
  tag normalization, content hashing, tombstone interpretation, OKF validation,
  duplicate recognition, and create/update/conflict decisions. Existing wire
  responses, client links, and per-project revisions are preserved.
- [`memory/query.go`](../memory/query.go) owns scope resolution, search pattern
  construction, pagination, pull conflicts, and discovery response shaping.
  This preserves existing filtered record reads; semantic retrieval is still
  a separate unfinished gate.
- [`storage/gateway_memory_records.go`](../storage/gateway_memory_records.go)
  exposes a transaction with record, revision, project, and client-link CRUD.
  Storage retains SQL, foreign keys, serialization, and atomic commits. The
  memory package supplies complete records and domain choices. HTTP decoding,
  authentication, and capability negotiation remain in the gateway adapter.

[`gateway/client/memories.go`](../gateway/client/memories.go) provides typed
authenticated list, push and pull methods. They transport records and do not
implement semantic retrieval or an offline memory store.

## Pinned local schema and import mapping

At tag `v1.13.11` the local SQLite schema has evolved to version 13. The core
`memories` table includes `id`, `content`, JSON tags, nullable `project`,
`agent`, and `source_file`, RFC3339 `created_at`/`updated_at`, `access_count`,
little-endian float32 `embedding` BLOB, optional `memory_type`, `content_raw`,
`superseded_by`, `condenser_version`, and `embedding_model`. IDs are UUIDs from
the original store and should be retained where possible. Model vectors are
derived data and should be validated against the source model identity or
recomputed; never import old vector bytes as valid under a different model.

Schema v9 adds canonical OKF concepts and history: `memory_concepts` holds
concept type/title/description/resource/status/staleness/generation metadata,
extensions, preserved frontmatter, current revision, and virtual path;
`memory_revisions` holds revision number, parent, operation/actor, full snapshot
JSON, content hash, and timestamp; `memory_sources`, `memory_verifications`,
`memory_relationships`, and `memory_concept_tombstones` preserve ordered source
metadata, verification provenance, relation endpoints/revisions/producers, and
deletion history. The OKF body remains the `memories.content` text. These are
not recoverable from gateway's current flat row unless the complete OKF payload
and relationships are carried in its `okf_json` representation; current
push/pull stores only the OKF JSON payload, not legacy revision history as
separate immutable rows.

Other migration facts:

- `project_working_context` in the reference is one project-keyed row with text, incrementing
  version, and timestamp; its content limit is 65,536 characters and
  `__global__` is forbidden. It is active task handoff state, not durable
  searchable memory. The user resolved that working context remains owned by
  the current task workflow; do not add memory CRUD for it or import it.
- `memory_gateway_sync` maps local memory ID + project to gateway memory ID,
  last server revision, pushed/pulled hashes, sync state, and tombstone fields.
  `project_gateway_sync_state` stores pull revision/cursor. A separate delete
  queue preserves unsent tombstones after the local memory row is deleted.
  Schema v13 adds `gateway_sync_identity` so mappings/cursors are bound to the
  endpoint. Do not transplant these IDs/revisions blindly to a different
  gateway.
- Model cache, FTS5 segment rows, and vector embeddings are derived/rebuildable.
  Keep current memory knowledge in gateway records, with source and verification
  metadata and aggregate access counts. Memory has no Git backing or history
  feature. Historical snapshots remain only in separate rollback evidence.
  Repository source and authored knowledge use their own Git workflow.
  Working context is excluded.
- The legacy project ident is derived from Git remote repository basename (or
  directory basename), lowercased. Different organizations with the same repo
  basename can collide. Map each legacy project explicitly to the authenticated
  gateway project ident; never infer mapping from task checkout path alone.
- `__global__` records require authorized global-scope access. Gateway sync
  already separates global durable records from project records and prohibits
  syncing WorkingContext. Preserve that boundary and enforce authorization for
  each read/write and any prefix lookup.
- Several legacy fields have no direct gateway column: `access_count`,
  `source_file`, `content_raw`, `superseded_by`, `condenser_version`, and
  `embedding_model`. `access_count` affects maintenance; `source_file` and
  `content_raw` preserve provenance/original text; supersession affects
  visibility; the model fields identify derived or curated state. Preserve
  source fields and aggregate access-count baselines through import. Rebuild
  derived vectors for the pinned model. Do not silently drop imported data; do
  not add canonical resource/version/history database tables.

| Legacy field | Candidate gateway mapping | Decision or validation needed |
|---|---|---|
| `id` | `gateway_memory_id` | Retain UUID if free; explicit old-ID to gateway-ID mapping on collision. |
| `project` (`__global__` for global scope) | route `project_ident` (`__global__` sentinel) | Resolve each old project ident explicitly against authorized gateway projects; preserve global authorization. |
| `content`, `memory_type`, `tags` | gateway `content`, `memory_type`, `tags` | Direct field mapping; preserve type/scope validation and original tag values before normalization. |
| `created_at`, `updated_at` (RFC3339 text) | gateway client timestamps (epoch milliseconds) | Convert with precision documented; keep source timestamps in provenance if exact textual preservation is required. |
| `agent`, `source_file`, provenance | gateway source agent/client/hostname plus `provenance_json` | Define a stable field mapping; gateway source identity is not necessarily the old agent identity. |
| `okf_json` concept plus `memory_concepts`, sources, verification and relationships | gateway `okf_json`, `concept_hash` | Current full OKF representation may carry structured fields; validate every field/link round trip. Gateway does not store immutable legacy revision snapshots separately. |
| embedding, model identity, FTS segments | derived gateway vector/FTS projection | Rebuild for the pinned model/tokenizer/parser version; these are not authoritative source records. |
| WorkingContext | task-owned context | Excluded from memory migration and memory CRUD. |

## Remaining import reconciliation

The shared gateway client now exposes typed record search/list, revision-aware
push, and paginated pull over the existing authenticated routes. A real temporary
gateway regression covers creation, updates, stale-base conflicts, pagination,
and tombstones. The current-record import described above uses these routes
and its authenticated import endpoint. Complete legacy retirement still needs
deletion/link reconciliation and the remaining supported workflows.

1. Map every legacy project to an authorized gateway scope, resolving
   repository-basename collisions and renamed repositories explicitly.
2. Retain each source UUID where possible. Stop for explicit resolution when a
   collision prevents safe retention; never merge by matching content or title.
3. Preserve current OKF metadata, sources, verifications, relationships,
   unresolved endpoints and aggregate access-count baselines in gateway memory.
   Reconcile tombstones without reviving deleted records. Do not move memory
   revisions into Git or a searchable history store.
4. Verify the configured destination endpoint and reconcile source/destination
   counts, IDs/mappings, scopes, tags, timestamps,
   tombstones, and hybrid result ordering before cleanup.
5. Rebuild existing vectors rather than importing them unless their model and
   format are independently proven identical.

Import must be read-only at source and resumable/idempotent at destination.
Cleanup follows successful reconciliation and is delegated when it mutates an
external project or application. Working context is not part of this import.

## Approved derived FTS5 and vector storage

The user approved this gateway-only derived index and retrieval path on
2026-12-06. Canonical current memory records remain `gateway_memories`; every
derived row can be recreated from a current authorized record and the explicitly
installed model.

Search and rebuild select the bound project's authorized gateway corpus,
including global memory and other-project prior art. Explicit global scope
selects global memory only. Search refreshes missing/stale projections once and
retries a consistent snapshot, using the same installed model and request
context. A guarded publication conflict or another concurrent change that
prevents readiness returns an explicit retry error. Neither operation downloads
models. Bound-project and global score multipliers are 1.5 and 1.25 respectively;
prior art has no scope multiplier. Current amux record content and tags
remain authoritative even when a retained OKF snapshot has older body or tags;
OKF supplies title, description, concept type, status, and stale-after metadata.
Optional reranker failure retains RRF results; embedding failure is an explicit
unavailable error. Startup recall and native MCP search use this retrieval path.
Migration 54 stores aggregate access counts independently of canonical content
revisions; get/search accounting follows successful response preparation.
Existing historical baselines remain unknown and cannot justify destructive
pruning. Graph expansion, supersession and legacy-data import remain incomplete.

Bound MCP store/get/update use the same gateway records as search. Current ID
and prefix lookup reconciles revision pages across authorized scopes; each
unique user-requested get uses the counted gateway read endpoint. This is not
a globally atomic multi-project pagination snapshot. Update preflight reads
remain uncounted, and writes retain revision conflicts. Explicit global stores
default to the legacy `user` type.

Structured updates to legacy OKF-backed records still require their complete
source snapshot: envelope `semantic_hash` hashes the full legacy semantic
snapshot, not the document codec projection. Missing current source metadata
must be restored by import; do not fabricate a snapshot or reuse a stale hash.

A small schema candidate is:

1. `gateway_memory_search_documents`: one row keyed by `memory_id` (foreign
   key to `gateway_memories.id`, cascade on physical deletion). Store the
   canonical `server_revision` that was projected, a projection-format version,
   an embedding model identity, vector dimension and nullable vector bytes.
   The model identity must cover the exact model and tokenizer asset SHA-256s,
   preprocessing/pooling/normalization version, and dimension, not merely a
   human-readable model name. Encode finite float32 values in little-endian
   order; MiniLM's 384 values occupy 1,536 bytes. A missing, invalid, wrong-size
   or wrong-model vector is not a usable semantic result.
2. `gateway_memory_search_segments`: integer primary key used as FTS rowid,
   `memory_id` foreign key, zero-based `segment_no`, optional heading path,
   and a unique `(memory_id, segment_no)` constraint. It maps a memory to its
   segment rows for atomic replacement and deletion.
3. `gateway_memory_segments_fts`: an FTS5 table with `searchable`, using the
   pinned `tokenize='porter unicode61'` setting and the segment table's rowid.
   The ordinary FTS table owns its text; the mapping table owns identity.
   Insert and delete matching rowids explicitly in the same transaction; do
   not add a second index owner or let independent triggers choose projection
   policy. Keep projection version distinct from embedding model identity.

The memory package builds segments with `ProjectSearchSegments`, constructs
and bounds FTS queries, chooses models, validates/decodes vectors and runs
`VectorSearch`, RRF, reranking, visibility and scope policy. Storage exposes
only transaction-scoped CRUD, a parameterized FTS candidate query, and bounded
reads of derived vectors/current canonical rows; it does not tokenize, generate
embeddings, fuse ranks, or choose a model. Gateway handlers authenticate and
resolve the allowed project/global scopes before calling memory. Any metadata
needed by the projection, including tags and OKF title, description, type and
status, must be read from the same canonical revision as content. The current
`content_hash` alone is insufficient: metadata and tombstones can change
without changing content.

For each canonical create, update, metadata change, or tombstone, the existing
`WithGatewayMemoryTx` boundary can invalidate the old derived document and FTS
rows in the same transaction as the canonical write. Domain code decides which
projections are needed; storage executes the supplied CRUD. Compute model output
outside the single-writer transaction. Then start a short transaction, re-read
the record, and publish a complete replacement only if its project, ID,
`server_revision`, and live/tombstone state still match the captured input.
Otherwise discard the result and retry from the newer record. Atomically
replace segment mappings, FTS rowids and the vector/document row. A stale or
partial build must never become visible as current. Index rebuild scans stable,
bounded pages of canonical IDs/revisions; a failed process can retry safely.
The row-level guard also handles a metadata-only revision even when the content
hash is unchanged. Existing records require an explicit rebuild/backfill plan;
legacy vectors are rebuilt unless model identity and format are independently
verified. Canonical knowledge history is imported into Git, not these derived
tables.

A search must use a consistent SQLite read snapshot and join each FTS/vector
candidate to the current live canonical record and matching derived revision,
projection version and model identity. Never return stale vectors or FTS rows.
The bound-project, global, and explicitly authorized other-project filters
must apply before candidate limits;
no unauthorized document or identifier may be returned. Search must detect
incomplete indexing for its authorized corpus and report the chosen explicit
unavailable/incomplete state rather than silently presenting lexical-only
results as hybrid. Concurrent updates after the snapshot must not attach old
scores to a newly loaded revision. The approved current-record implementation
refreshes missing/stale projections once within the search context, then returns
an explicit retry error if concurrent changes still prevent readiness;
startup recall applies a five-second deadline and fails softly without a helper
fallback.

Pinned lexical behavior to reproduce in `memory/`: trim input; return no FTS
hits for empty, NUL-containing, or over-4,096-code-point queries; retain at
most 64 whitespace-delimited tokens, preserve the uppercase FTS operators and
quote other non-alphanumeric/underscore tokens as the reference does. Query
segments ordered by ascending `bm25`, memory ID and numeric segment ordinal,
with the reference's eight-times segment overfetch. Convert the negated score
to float32, collapse segments to the best score per memory, then order by score
descending and ID. Malformed FTS expressions yield an empty lexical list; this
does not permit skipping query embedding. Vector scan ordering and tie policy
must be made explicit, since the pinned source has no SQL `ORDER BY` on its
embedding read. Use the existing `memory/` vector and fusion code rather than
introducing a database-specific vector extension before corpus size warrants it.

The current-record implementation reads vectors in canonical memory-ID order,
so equal cosine scores preserve that order. Float32 lexical-score ties use ID
order; fusion ties preserve first-seen lexical then vector order. These explicit
deterministic choices do not claim to reproduce an unspecified legacy SQL or
HashMap iteration order. The four-document pinned-runtime golden checks result
IDs/order with reranking on, off and an invalid FTS query, plus a case with
expired stale-after metadata and a deprecated concept. It does not establish
reference tied-order, supersession, graph or cross-scope parity.

The proposed shared FTS table follows the pinned whole-corpus BM25 statistics.
Authorization filters apply to returned candidates before limits; other scopes
can still influence document frequencies and ordering. This provides record
access isolation, without promising independent per-scope ranking statistics.
Keep one index rather than introducing partitions and another rank-combination
policy. See the [SQLite FTS5 tokenizer and BM25 documentation](https://www.sqlite.org/fts5.html).

Isolated feasibility evidence is in `target/native-fts-proof/` (ignored,
rebuildable). The current `modernc.org/sqlite` v1.62.0 build reports SQLite
3.54.1 and executes FTS5 with the pinned tokenizer. A synthetic fixture agrees
with the local SQLite CLI on segment ordering and numeric BM25 output, including
Porter stemming, Latin diacritic folding, OR and malformed MATCH. Separately,
`memory 1.13.11` stored two isolated records using a copied local model cache;
its actual generated segment rows were read from the isolated database and the
pinned source's FTS SQL returned the same results through modernc and the local
SQLite CLI. The pinned CLI's hybrid searches also returned the expected first
record for `running` and `cafe`, with reranking disabled. Both SQL engines on
this host report SQLite 3.54.1, so this is not independent proof of a different
SQLite version or complete native-versus-reference hybrid ranking. No user
memory or external state was opened or changed.
