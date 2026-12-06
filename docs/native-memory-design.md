# Native memory retrieval and migration design notes

These notes compare agent-memory `v1.13.11`
(`b8b609ba1ee7865f799fda8759a689377fd8ba89`) with amux's memory and gateway
implementation. They describe the current inference backend, remaining
retrieval work and migration questions. On 2026-12-06 the user approved the
three derived search tables and native retrieval for existing amux records.
Legacy-memory import remains separate and unapproved.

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
identity and explicit project/ID mappings, then compare destination revisions,
hashes, deletion state and history. Equal aggregate counts cannot establish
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
6. Should existing embeddings be discarded and rebuilt (safe but requires
   model provisioning and time), or imported only when the model ID and
   vector format are proven identical? Derived vectors should not be
   authoritative migration records.

These choices precede an importer. A later import should be read-only at source,
resumable/idempotent at destination, and reconcile source/destination counts,
IDs/mappings, scopes, tags, timestamps, concepts/revisions/links, tombstones,
working context, and representative hybrid result ordering.

## Approved derived FTS5 and vector storage

The user approved this gateway-only derived index and retrieval path on
2026-12-06. This does not approve legacy-data import. Canonical records remain
`gateway_memories`; every derived row can be
recreated from a current authorized record and the explicitly installed model.

The implementation provides explicit scope rebuilds and returns an incomplete
index error from search until all live records in that scope have usable current
projections. Neither search nor rebuild downloads models. These commands use
one explicitly selected gateway project or global scope; they do not replace
the legacy all-local-project MCP/startup corpus while its identity and
authorization mapping remain unresolved. Current amux record content and tags
remain authoritative even when a retained OKF snapshot has older body or tags;
OKF supplies title, description, concept type, status, and stale-after metadata.
Optional reranker failure retains RRF results; embedding failure is an explicit
unavailable error. Graph expansion, supersession, access-count history, and
legacy-data migration are not established by this current-record slice.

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
no legacy history or vectors are imported by this proposal.

A search must use a consistent SQLite read snapshot and join each FTS/vector
candidate to the current live canonical record and matching derived revision,
projection version and model identity. Never return stale vectors or FTS rows.
The project/global authorization filter must apply before candidate limits;
no unauthorized document or identifier may be returned. Search must detect
incomplete indexing for its authorized corpus and report the chosen explicit
unavailable/incomplete state rather than silently presenting lexical-only
results as hybrid. Concurrent updates after the snapshot must not attach old
scores to a newly loaded revision. The approved current-record implementation
returns an explicit indexing error instead of rebuilding within a search;
startup recall still needs its separately defined bounded fail-soft cutover.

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
