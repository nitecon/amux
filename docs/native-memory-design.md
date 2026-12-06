# Native memory retrieval and migration design notes

This is a read-only design investigation of agent-memory `v1.13.11`
(`b8b609ba1ee7865f799fda8759a689377fd8ba89`) and the current amux gateway
memory implementation. It recommends a package boundary and records migration
questions; it does not implement a database migration or commit to an inference
runtime.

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
3. Search only within the caller-authorized project/global corpus. Existing
   gateway list is project-scoped; it is not a replacement for the legacy
   all-local-project corpus. The native API needs an explicit authorization
   contract for any cross-project recall before it can preserve that behavior.
   Otherwise narrowing recall to current project plus explicitly authorized
   global memory is a product behavior change to discuss.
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

## Runtime and license gate

An isolated Linux Go proof now runs the pinned MiniLM and Jina ONNX models
using `onnxruntime_go` v1.38.0, ONNX Runtime 1.31.0, and `sugarme/tokenizer`
v0.3.0. The proof compared stored float32 vectors from the actual pinned memory
binary with Go output for ASCII, mixed accented/CJK text, and a 256-token
truncation fixture: maximum absolute difference was approximately `1.1e-7`.
An English three-document rerank order also matched after using the reference
document projection. This establishes feasibility on those fixtures, not full
retrieval or platform parity.

The tokenizer's handling of null `strip_accents` did not initially match the
reference. The proof applies model-specific NFD/BERT normalization; broader
Unicode and reranker tokenization conformance remain required. The reference
also preserves pre-rerank ordering when both scope boosts are disabled; native
retrieval primitives retain that behavior. No inference dependency has been
adopted by production amux yet. Runtime assets and notices, static-container
dependencies, Windows/macOS loading, and clean-install inference remain gates.

The pinned crate uses FastEmbed's ONNX Runtime backend and tokenizers; amux has
not yet established a production Go inference runtime. The old Go port
[`fastembed-go`](https://github.com/Anush008/fastembed-go) is archived as of
2026-01-15. The `onnxruntime_go` binding requires cgo and a target-specific
ONNX Runtime shared library; its repository notes gaps in bundled runtime
coverage, including Linux x86_64, and a MinGW toolchain requirement on Windows.
That makes cross-compilation and packaging a real gate for amux's Linux x86_64,
Windows x86_64, and macOS ARM64 release targets. Do not add that dependency
until CI builds and packages the library, models, and tokenizer assets on each
target.

The pinned agent-memory project and FastEmbed crate declare Apache-2.0. The
model cards also declare Apache-2.0 for
[Qdrant's ONNX all-MiniLM-L6-v2](https://huggingface.co/Qdrant/all-MiniLM-L6-v2-onnx)
and [Jina Reranker v1 Turbo English](https://huggingface.co/jinaai/jina-reranker-v1-turbo-en).
The Go ONNX binding is MIT-licensed. These are useful initial signals, not a
complete redistribution review: pin the actual ONNX model files, tokenizer,
runtime libraries, and notices with checksums and verify each artifact's
license for packaging. ONNX Runtime/API version and native-library choices
must be tested against the release targets.

Two viable directions remain open: a supported Go ONNX/tokenizer stack with
reproduced preprocessing and numerical parity, or a small native inference
boundary that ships the same ONNX runtime/model artifacts. The archived
fastembed-go wrapper is a reference, not an assumed dependency. Exact tokenizer
inputs, truncation, pooling/normalization, and reranker document formatting
must match the pinned v1.13.11 behavior.

## Existing amux gateway boundary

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

There is no Go `gateway/client` memory transport wrapper in the inspected tree.
The routes are reusable server-side APIs, but enrolled clients need a thin
authenticated client adapter before native CLI/MCP memory requests can reuse
them through existing gateway connectivity.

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

- `project_working_context` is one project-keyed row with text, incrementing
  version, and timestamp; its content limit is 65,536 characters and
  `__global__` is forbidden. It is active handoff state, not durable searchable
  memory. The inspected amux gateway has no equivalent WorkingContext table
  or CRUD route yet, so cross-client working-context support needs a gateway
  storage/API addition or a discussed behavior change.
- `memory_gateway_sync` maps local memory ID + project to gateway memory ID,
  last server revision, pushed/pulled hashes, sync state, and tombstone fields.
  `project_gateway_sync_state` stores pull revision/cursor. A separate delete
  queue preserves unsent tombstones after the local memory row is deleted.
  Schema v13 adds `gateway_sync_identity` so mappings/cursors are bound to the
  endpoint. Do not transplant these IDs/revisions blindly to a different
  gateway.
- Model cache, FTS5 segment rows, and vector embeddings are derived/rebuildable;
  memory rows, user-authored OKF, source/verification/link metadata, revision
  history, tombstones, and working context need explicit accounting.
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
  visibility; the model fields identify derived or curated state. Decide which
  are preserved in OKF/provenance, which need a gateway column/table, and which
  are intentionally rebuilt or retired. Do not silently drop them during an
  import.

| Legacy field | Candidate gateway mapping | Decision or validation needed |
|---|---|---|
| `id` | `gateway_memory_id` | Retain UUID if free; explicit old-ID to gateway-ID mapping on collision. |
| `project` (`__global__` for global scope) | route `project_ident` (`__global__` sentinel) | Resolve each old project ident explicitly against authorized gateway projects; preserve global authorization. |
| `content`, `memory_type`, `tags` | gateway `content`, `memory_type`, `tags` | Direct field mapping; preserve type/scope validation and original tag values before normalization. |
| `created_at`, `updated_at` (RFC3339 text) | gateway client timestamps (epoch milliseconds) | Convert with precision documented; keep source timestamps in provenance if exact textual preservation is required. |
| `agent`, `source_file`, provenance | gateway source agent/client/hostname plus `provenance_json` | Define a stable field mapping; gateway source identity is not necessarily the old agent identity. |
| `okf_json` concept plus `memory_concepts`, sources, verification and relationships | gateway `okf_json`, `concept_hash` | Current full OKF representation may carry structured fields; validate every field/link round trip. Gateway does not store immutable legacy revision snapshots separately. |
| embedding, model identity, FTS segments | derived gateway vector/FTS projection | Rebuild for the pinned model/tokenizer/parser version; these are not authoritative source records. |
| WorkingContext | no current gateway equivalent | Add authenticated project-scoped CRUD or decide an explicit alternative before cutover. |

## Questions requiring user discussion before import

The shared gateway client now exposes typed record search/list, revision-aware
push, and paginated pull over the existing authenticated routes. A real temporary
gateway regression covers creation, updates, stale-base conflicts, pagination,
and tombstones. These are record transport methods, not hybrid retrieval or an
offline memory store, and do not implement an import.

1. Should imported IDs remain the original UUIDs or use an explicit mapping
   when a gateway already has that ID? The current gateway ID is global across
   records, while revisions are scoped by project.
2. What is the authoritative mapping from legacy repository-basename projects
   to gateway project idents when there are collisions, multiple installations,
   or renamed repositories?
3. Should working context be imported as active current-project handoff state,
   retained only in the legacy store until cutover, or copied as an explicitly
   labeled durable memory? It is not equivalent to a regular memory.
4. How should OKF revision history, source/verifier metadata, unresolved
   relationship refs, and tombstones map where the gateway stores only the
   current record/OKF payload? Preserve in new gateway tables or export an
   immutable archive before cutover; do not silently discard them.
5. How should project cross-recall work under gateway authorization? Legacy
   search could rank records from every project in a local database, but the
   current gateway list route is project-scoped. Explicit global permission or
   another authorized corpus query is needed to preserve the old result set.
6. Should existing embeddings be discarded and rebuilt (safe but may require
   first-run model downloads and time), or imported only when the model ID and
   vector format are proven identical? Derived vectors should not be
   authoritative migration records.

These choices precede an importer. A later import should be read-only at source,
resumable/idempotent at destination, and reconcile source/destination counts,
IDs/mappings, scopes, tags, timestamps, concepts/revisions/links, tombstones,
working context, and representative hybrid result ordering.
