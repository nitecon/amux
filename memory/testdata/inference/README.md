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
