These fixtures contain synthetic text only. The three little-endian float32
embedding vectors were captured from the installed pinned `memory 1.13.11` by
storing each text in an isolated temporary state and reading its stored vector.
The inputs are, respectively, the first document in ranking.json,
`Café naïve résumé: 漢字, kittens sleep!`, and `The cat sleeps. ` repeated
400 times. The last exceeds the reference's 256-token truncation limit.

ranking.json was captured independently with `memory 1.13.11`: create an empty
isolated state with the pinned MiniLM/Jina assets in its model cache, store the
three documents in the listed order with `--project inference-fixture`, then
run `memory search --project inference-fixture --graph-depth 0` for the query,
first with and then without `--no-project-boost`. The arrays refer to document
indices, not generated IDs. All documents have the same project multiplier.
The boosted order checks the relative reranker order; the disabled-boost order
records the reference's preservation of pre-rerank order. This is not a full
end-to-end native retrieval comparison. The CLI does not output raw scores.

reference-hybrid.json is a separate four-document capture from the checksum-
pinned Linux memory 1.13.11 executable. Its archive and executable hashes are
recorded in the fixture. All records are synthetic, project-scoped, and use
unchanged body/title/type/tag descriptors with the models from manifest.json.
The query runs at graph depth zero, limit ten and default scope boosts, with
MEMORY_RERANK=1 and MEMORY_RERANK=0; a third search uses the invalid FTS query
AND with reranking disabled. TestInferenceRuntime reconstructs those descriptors
in gateway SQLite, rebuilds with native inference, and checks exact IDs/order
through the production hybrid retrieval path. A lifecycle case updates the
canonical reference OKF documents with revision checks, verifies the metadata
survives search, then checks stale downranking and deprecated exclusion against
the native rebuild/search path. These cases do not establish legacy tie
ordering, supersession, graph, or cross-scope parity.
