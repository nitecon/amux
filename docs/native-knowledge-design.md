# Native durable knowledge design proposal

**Status:** design for discussion only. No schema, importer, or API change is authorized by this document. It records a minimal target model and the decisions that must be settled before migration work.

## Why the ownership boundary matters

The bounded read-only inventory covered 303 local agent-tools project databases. It found 6,570 `okf-synth` resources and 339 `okf-observe` resources. Those observations own 2,228 `okf/0.2 links_to` edges, and one observation has four versions. In total, 791 version rows are noncurrent; 116 more belong to resources with a NULL current-version pointer. These observations, links, and histories are durable project knowledge. They must remain available after a checkout is removed, a machine is retired, or a user starts on a fresh machine.

The scan also found 3,087 resources with no versions. Another 116 resources have versions but no current-version pointer, for 3,203 resources whose current pointer is NULL. Preserve those states as observed; do not invent a current version or drop the resource. No unowned version rows were found in the scan. These counts describe that frozen read-only pass, not every legacy store or a transactional snapshot of all databases.

Code-index records have a different lifetime. `storage.CodeIndexKey` scopes them by gateway project, authenticated owner scope, and checkout ID. Each snapshot has a content fingerprint and parser version. This is appropriate for active source positions, symbols, and extracted relationships: a checkout can be reindexed and its view can be deleted independently. It is not an ownership key for authored or observed knowledge. Putting project observations or their version history only in `code_indexes`, a machine profile, or a checkout would strand that data on cleanup or a fresh machine.

## Keep two kinds of state separate

### Selected-checkout active view

Reuse the current code-index identity and validation rules for a selected checkout: gateway project, authenticated owner scope, checkout ID, repository identity, content fingerprint, parser version, per-file content hashes, symbols, and extracted/resolved code relationships. It answers “what does this exact checkout contain now?” It is replaceable when source or parser inputs change.

An active-view row may point to canonical repository resources by stable resource ID and verified source URI/hash when a consumer needs that link. Such a pointer is only a view mapping. A parser snapshot must not become the authority for an observation's content or history. Old file/symbol rows may be retained as archived source records when required for fidelity, but they are not current code positions unless their checkout fingerprint and parser revision are verified against the selected source.

### Canonical project knowledge

Store durable resources under the authenticated, stable gateway project identity, independently of `owner_scope`, checkout ID, and machine. The minimal conceptual model is:

1. A **resource** row with stable ID, gateway project, exact opaque canonical URI, namespace, external ID, kind, title/description, origin kind and origin ID, authority, status, stale-after value, creation/update values, and preserved metadata. Keep the current-version pointer nullable.
2. Immutable **version** rows with stable ID, owning resource ID, source format, full body, raw metadata/frontmatter, generated-by/at data, and source snapshot fields. Preserve all source versions, including noncurrent rows. The current pointer selects a version only when the source actually supplies one.
3. The version's source relationship data, initially preserved as an opaque, validated edge JSON snapshot if round-trip tests show that all endpoints, unresolved references, relation/extractor/confidence values, and source-version ownership survive. Normalize edges into a small CRUD table only if actual graph queries require indexed traversal or the JSON round-trip gate fails. Do not add a general-purpose registry or copy the legacy database schema wholesale.

The resource/version rows are project-owned durable records. Project access controls their reads and writes; machine identity can record who submitted a change but must not determine whether the record exists. Global records, if selected for migration, remain a separate explicitly authorized scope rather than being assigned to a checkout.

## Reuse existing amux infrastructure

The current gateway memory path already provides useful transport and transactional patterns. `storage.GatewayMemory` holds current content, type, tags, hashes, optional OKF JSON, provenance/source metadata, client timestamps, server revision, and tombstones. `memory/` owns validation, IDs, conflict handling, record scope and current-record reads; `gateway/client/` provides authenticated list/push/pull transport. `storage.WithGatewayMemoryTx` provides atomic CRUD, project foreign keys, revision checks, and client links.

That is a good base for authentication, gateway project resolution, revision-aware writes, tombstones, and current-record CLI operations. It is not yet the canonical knowledge model: the current row is a flat current record; there is no immutable version table, canonical URI/origin/authority set, nullable current-version relationship, or independent observation history API. Existing `OKF` JSON and provenance fields may hold some structured values, but current serialization and CRUD do not yet prove exact round-trip preservation of legacy raw metadata and revisions. A schema discussion must decide whether to evolve these records or add the minimal resource/version rows above; do not treat the current CRUD endpoint as a completed migration path.

Keep the existing ownership rules: parsing, source normalization, OKF interpretation, graph decisions, ranking, lifecycle policy, and orchestration belong in the single `tools/` or `memory/` package. `storage/` performs CRUD and guarded atomic writes only. Gateway handlers and client/MCP/CLI adapters remain thin. Do not overload artifacts, patterns, tasks, reviews, or skills: their owner, mutability, retention, and access lifecycles do not match project knowledge resources.

## Import mapping and current-view safety

An eventual importer must read legacy sources without modifying them and explicitly map each legacy project identifier to an authorized gateway project. The old local project identity can be based on a repository basename and may collide across organizations or renamed repositories; a checkout path alone cannot resolve it. Preserve original IDs when possible and write an explicit source-to-destination mapping when an ID collision requires a new gateway ID.

Import must preserve opaque URI bytes, origin kind/ID, authority, status, metadata/frontmatter, version bodies and source formats, timestamps, edge endpoints and resolution state, and all noncurrent history. In particular, retain the 339 `okf-observe` records and their 2,228 edges, and reconcile all 791 known noncurrent version rows. For current-code display and search, rebuild the selected checkout view from the chosen checkout and current parser; do not publish stale source positions from a legacy database as active. Retaining an old code resource/version for provenance does not make its positions current.

Null and missing cases are data, not migration errors to paper over: preserve resources with no versions, resources with versions but a NULL current pointer, and the explicit pointer state. Do not create fabricated body versions or select a convenient historical row. The inventory found no unowned version rows, but the importer still needs an explicit reject/quarantine path if source/destination reconciliation discovers any.

Derived vectors, FTS segments, and code parser indexes can be rebuilt from canonical bodies or a verified checkout and pinned tool/model inputs. Their model/parser identity should be stored with the derived view. They must not replace source bodies, metadata, observations, IDs, or revision history.

## Decisions needed before implementation

1. Map each legacy project to a gateway project, including basename collisions, renamed repositories, projects no longer present, and records under global scope. State who is authorized to perform the mapping.
2. Decide stable resource ID policy and collision behavior. Keep an explicit mapping; never silently merge equal titles, content, or URIs.
3. Decide whether canonical resources/versions evolve the current gateway memory model or use new resource/version tables. Define exact JSON/API behavior for reading current versus historical versions and preserving opaque URIs/frontmatter.
4. Confirm whether version-owned edge JSON is sufficient for the first cut. Require round-trip tests for resolved and unresolved references, old-version edges, and observation graph access before accepting it. If not, identify the exact indexed graph query that requires a normalized edge table.
5. Define global-scope authorization and behavior for projectwide observations. Project knowledge cannot be keyed only to the machine or checkout that happened to import it.
6. Decide retention of resource-access counts and producer state. The aggregate scan found 1,804 access rows (sum 12,831) and 1,934 producer-state rows but did not group these by origin ID. Determine whether to preserve or rebuild them before retiring source stores.
7. Decide how to export or preserve local working context. It is active handoff state, not an observation or a versioned resource, and current gateway memory CRUD is not a substitute.

No choice about a user-facing history format or archival export is made here.

## Acceptance gates before legacy retirement

| Area | Required evidence |
|---|---|
| Ownership and isolation | Two checkouts and two enrolled machines for one gateway project see the same authorized observation/history corpus. Deleting or rebuilding one checkout index leaves canonical resources and histories intact. A selected checkout only publishes code positions for its verified fingerprint/parser version. |
| Source-to-destination reconciliation | Read-only inventory totals reconcile by legacy project and origin. Preserve all 339 observed resources, all 2,228 observed-resource edges, all 791 noncurrent version rows, all NULL/missing current-pointer states, and stable IDs or explicit ID mappings. Reconcile all 38,236 resources and 35,940 versions unless the user explicitly approves a documented exclusion. |
| Round-trip fidelity | Exact opaque URI, origin/authority/status, raw frontmatter/body, timestamps, current pointer, version history, edge ownership and unresolved endpoints survive export/import/export comparisons. No body or metadata is silently normalized away. |
| Authorization | Project reads/writes require the selected authenticated project; global scope requires explicit authorization. An enrolled machine's index owner scope never grants ownership of projectwide observations. Cross-project requests are denied or use an explicitly authorized project selection. |
| Idempotency and recovery | Repeating an import does not duplicate resources, versions, or edges. A conflict or process interruption can resume from durable source-to-destination mapping without deleting or mutating source data. |
| Active code view | Stale legacy file/symbol positions are not returned as current. Fresh index results are compared against the selected checkout's content fingerprint, parser version, and per-file hashes. |
| Retrieval | Once native hybrid retrieval is wired, compare result IDs and order on fixed observation/concept fixtures with lexical-only, semantic-only, scope, stale, and historical-edge cases. Do not count keyword-only CRUD search as retrieval parity. |
| Cutover | All preservation decisions are documented, aggregate counts reconcile, representative IDs/content/edges are verified, and backup/rollback has been exercised before legacy stores or helper behavior are removed. |

