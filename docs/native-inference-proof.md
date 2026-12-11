# Native inference proof and packaging considerations

Status: `memory/` contains an inference backend using the tested ONNX Runtime
and tokenizer. Its original proof passed native Linux x86_64, macOS ARM64 and
Windows x86_64 CI, including an offline Linux scratch Docker run, at `f024f15`.
The backend and its release packaging passed all three platforms at `5fc1ca3`,
including both model tests in the isolated offline scratch image. Explicit
provisioning and readiness checks passed all three platforms at `6de6253`
(CI run `47647070853`), including actual offline execution in the production
Linux Docker image. The gateway now provides native hybrid retrieval, while
bound MCP retrieval and startup recall now share that native path. A local
offline memory store and complete legacy-data import remain incomplete. The existing product
minimum remains macOS 12.0. These fixtures do not establish full retrieval parity.

## Backend and observed evidence

The backend uses `github.com/sugarme/tokenizer` v0.3.0,
`github.com/yalue/onnxruntime_go` v1.11.0 and ONNX Runtime 1.18.1. It applies
model-specific NFD/BERT normalization, truncation, mean pooling and L2
normalization. The synthetic embedding fixtures were extracted from pinned
`memory` v1.13.11. On the inspected Linux host the ASCII, accented/CJK and
256-token truncation vectors each had zero float32 maximum difference. The
Jina single-example logits were approximately
`[-0.7736261, -3.7150898, -1.9287102]`, with padded batch values within about
2e-6. These logits currently have no independently captured pinned-reference
logit golden. The saved reference search output orders kittens, feline, train;
the direct Jina logit order is feline, kittens, train. The pinned retrieval path
can preserve pre-rerank RRF order when both scope boosts are disabled. Do not
infer either an inference failure or complete ranking parity from this fixture.

The v1.11.0 binding embeds ONNX Runtime API version 18. The 1.18.1 NuGet ARM64
macOS library declares minimum macOS 11.0; the 1.20.1 library declares 13.3,
and the 1.31.0 library declares 14.0. The app's
[`Info.plist`](../packaging/macos/Info.plist) declares 12.0. The older pair is
therefore a candidate for the existing floor, not proof that it runs on macOS
12. Both models and the backend passed the three-platform CI fixtures;
complete retrieval parity testing remains outstanding. ONNX Runtime documents the API version
negotiation through [`OrtApiBase.GetApi`](https://onnxruntime.ai/docs/api/c/struct_ort_api_base.html).

`InferenceAssetDirectory()` resolves `$HOME/.amux/inference`. `OpenInference`
verifies locally provisioned files using the embedded manifest, then initializes
the sessions; it does not download or install files. The explicit
`InstallInferenceAssets(ctx, progress)` operation downloads and verifies missing
assets, publishes each atomically, and retains verified completed files for
retry. It also installs the pinned runtime and model license notices. The
`CheckInference(ctx)` operation verifies the installed assets and exercises
both models. The required layout is:

```text
minilm/model.onnx
minilm/tokenizer.json
jina/model.onnx
jina/tokenizer.json
runtime/libonnxruntime.so          # Linux
runtime/libonnxruntime.dylib       # macOS
runtime/onnxruntime.dll            # Windows
runtime/onnxruntime_providers_shared.dll # Windows
```

Provision only the runtime files for the platform. `Embed` returns the MiniLM
vector, and `Rerank` accepts already formatted documents and returns sigmoid
scores in input order. One process may hold one active inference environment;
`Close` releases it. Calls are serialized and each session uses two intra-op
threads and one inter-op thread. Context cancellation is checked during asset
verification, while waiting for ownership, and around inference calls. An
in-flight native call itself cannot be interrupted; `Close` waits for it.
The explicit CLI commands are `amux memory models install` and
`amux memory models check`. For gateway retrieval, run them as the gateway's
operating-system user so the gateway can read that user's installed assets.
MCP retrieval, native startup recall and a local offline memory store are not
yet implemented.

## Reproducible artifact inventory

All hashes below are SHA-256 of the bytes in the inspected local proof. The
NuGet package hashes were checked against the downloaded official package.
Verify every download again in CI before extraction or execution. The model
revisions match the local pinned-reference process's observed cache paths; the
model weight hashes also match the Hugging Face LFS metadata. The listed model
cards at those revisions declare Apache-2.0. Retain their license notices when
redistributing weights; this proof does not change the release package.

| Artifact | Pinned revision or version | SHA-256 |
| --- | --- | --- |
| [Microsoft.ML.OnnxRuntime NuGet](https://api.nuget.org/v3-flatcontainer/microsoft.ml.onnxruntime/1.18.1/microsoft.ml.onnxruntime.1.18.1.nupkg) | 1.18.1 | `e1fdeb5359407c948569905b4eb76af50b8bdb38b2bd3f2ad6516fe4a7186d6a` |
| NuGet `runtimes/linux-x64/native/libonnxruntime.so` | 1.18.1 | `1147caa734d19f7549f90a659aa9ca444366eeb80a596900d19d242145a9f4c9` |
| NuGet `runtimes/osx-arm64/native/libonnxruntime.dylib` | 1.18.1 | `cf0c4da3d0ccae9b71cc854333e716d162869a3c42f9017b142408542fcec9b7` |
| NuGet `runtimes/win-x64/native/onnxruntime.dll` | 1.18.1 | `c707fd4b555781b0d7ac6f6d64f2e94227793f9d21283664638c21817fe5597d` |
| NuGet `runtimes/win-x64/native/onnxruntime_providers_shared.dll` | 1.18.1 | `680ef1621db3bd8d6fb3aa241e4a8a2705e437a7aa4d2b9824f728adf9df229c` |
| [MiniLM `model.onnx`](https://huggingface.co/Qdrant/all-MiniLM-L6-v2-onnx/tree/d13954661f83248295ba75c1ed411eef3b7b936e) | `d13954661f83248295ba75c1ed411eef3b7b936e` | `bbd7b466f6d58e646fdc2bd5fd67b2f5e93c0b687011bd4548c420f7bd46f0c5` |
| MiniLM `tokenizer.json` | same revision | `851ca67100d372ca3ae031a6abd168f53489eebfd7d89523f35c5c9b4d372c3c` |
| MiniLM `config.json` | same revision | `1b4d8e2a3988377ed8b519a31d8d31025a25f1c5f8606998e8014111438efcd7` |
| MiniLM `tokenizer_config.json` | same revision | `abda01c8c14c5151ae498aceb30db406d6b91242c394fd88d3b6fd5a63a101e6` |
| MiniLM `special_tokens_map.json` | same revision | `5d5b662e421ea9fac075174bb0688ee0d9431699900b90662acd44b2a350503a` |
| [Jina `onnx/model.onnx`](https://huggingface.co/jinaai/jina-reranker-v1-turbo-en/tree/b8c14f4e723d9e0aab4732a7b7b93741eeeb77c2) | `b8c14f4e723d9e0aab4732a7b7b93741eeeb77c2` | `c1296c66c119de645fa9cdee536d8637740efe85224cfa270281e50f213aa565` |
| Jina `tokenizer.json` | same revision | `0046da43cc8c424b317f56b092b0512aaaa65c4f925d2f16af9d9eeb4d0ef902` |
| Jina `config.json` | same revision | `e050ff6a15ae9295e84882fa0e98051bd8754856cd5201395ebf00ce9f2d609b` |
| Jina `tokenizer_config.json` | same revision | `d291c6652d96d56ffdbcf1ea19d9bae5ed79003f7648c627e725a619227ce8fa` |
| Jina `special_tokens_map.json` | same revision | `06e405a36dfe4b9604f484f6a1e619af1a7f7d09e34a8555eb0b77b66318067f` |

NuGet's 1.18.1 native RID set includes
Linux x64, macOS ARM64, and Windows x64. This package has no Linux x64
`providers_shared` file; the Windows package contains one. The CPU proof must
verify which files it actually loads on each target rather than assuming they
are interchangeable with GPU-provider packages.

Keep the package's MIT `LICENSE` and `ThirdPartyNotices.txt` with any deployed
runtime. `onnxruntime_go` v1.11.0 is MIT and `sugarme/tokenizer` v0.3.0 is
Apache-2.0; Go dependency notices are in `packaging/third-party-licenses.txt`.
Microsoft's
[Visual C++ redistribution terms](https://learn.microsoft.com/en-us/cpp/windows/latest-supported-vc-redist)
are separate from ONNX Runtime's MIT license and require review before bundling
or distributing the VC runtime. The model files are approximately 90 MB and
151 MB respectively before tokenizers, native libraries, and caches.

## CI proof

The tagged test in `memory/inference_proof_test.go` uses a small manifest of
immutable URLs, sizes, and SHA-256 values. The SDK and tokenizer are now direct
root-module dependencies. CI still copies module files to an ignored
`target/proof.mod` for the tagged tests; no updater or release archive changes
are needed. The workflow fetches the exact package and model files into an isolated CI cache;
validate the package and each extracted/native file as well as all model and
tokenizer hashes on every use, including cache hits. Restrict extracted paths
to the allowlist. Keep synthetic golden vectors and token IDs as small source
fixtures, not the proof's local SQLite database, logs, user data, large model
files, or an installed profile.

The workflow runs the original proof and the new backend tests natively on
Linux x86_64, Windows x86_64, and macOS ARM64. Each job uses the same
1.18.1 API-18 library and byte-identical model/tokenizer snapshots, an explicit
absolute library path, CPU execution, fixed test data, empty isolated HOME and
model cache, no installed `memory` helper, and fail-closed initialization. It
logs platform, architecture, binding/runtime versions, asset hashes and test
results. The tests assert the model outputs and fail on missing files, bad
checksums, invalid tensor shapes or unsupported platforms. A cache is a speed
optimization, not a source of truth.

Tests should compare:

1. Exact token IDs, special tokens, masks, type IDs, truncation/padding, and
   pair ordering for ASCII, punctuation, composed/decomposed accents, CJK,
   non-BMP text, empty input, and long input on both tokenizers. Check the
   NFD/BERT workaround against the pinned reference rather than assuming it is
   generally correct.
2. Every MiniLM vector component against independently stored pinned-reference
   float32 vectors, plus vector length and normalization. Use an explicit,
   reviewed numerical tolerance; `1e-5` is a provisional cross-platform gate,
   not a measured guarantee. Record maxima by platform and tighten as justified.
3. Jina pair tokenization and raw scores against an independently captured
   pinned FastEmbed/reference result, plus sigmoid scores, batch/single
   equivalence, distinct lengths/padding, and ranking. The current printed
   Linux logits are only candidate outputs; do not turn them into the sole
   oracle. Obtain the reference with a reproducible isolated harness using the
   pinned implementation and exact model files, without modifying its source
   checkout. Record how the oracle was captured.
4. Later, separately test end-to-end memory retrieval IDs/order, including
   scope boosts, the disabled-boost RRF behavior, graph expansion, ties,
   stale records, and missing or corrupt model/runtime handling. The low-level
   inference proof alone cannot establish these results.

CI's macos-15 runner can test loading and numerical behavior but cannot prove
macOS 12 or 13 execution. Keep the existing macOS 12 floor, inspect library
minimum OS and imports, and record older-OS execution as a validation gap until
a suitable runner is available. Run Windows on
a clean supported x64 machine with and without the required VC redistributable,
checking the diagnosed failure and the supported installation path. The NuGet
DLL imports `MSVCP140`, `MSVCP140_1`, `VCRUNTIME140`, `VCRUNTIME140_1` and UCRT;
the existing GitHub Windows image may already have these installed and is not
a clean-install proof. Check the built Go executable's own imports as well.
Windows tests must load the DLL from an explicit verified path and execute both
models; compiling on Linux or passing a startup `--help` test is insufficient.
The binding calls `LoadLibrary` on Windows. The new backend first loads the
verified absolute path using `LoadLibraryEx` with DLL-directory and System32
search flags, without changing process-wide search settings. The new Windows
backend test and clean-install behavior remain to be verified in CI; an absolute
path alone does not constrain [dependency lookup](https://learn.microsoft.com/en-us/windows/win32/dlls/dynamic-link-library-search-order).

The Linux x64 runtime depends on the dynamic loader, glibc through 2.27,
`libstdc++.so.6` through GLIBCXX_3.4.22, `libgcc_s`, `libm`, `libdl`, `librt`
and pthread libraries. The production `scratch` image now builds Amux dynamically
and copies the builder's resolved loader and shared-library closure, CA roots,
and package notices. `HOME=/data` keeps explicitly provisioned assets on the
persistent data volume. Weights and ONNX Runtime remain outside the image.
The Linux proof workflow compiles the tagged test dynamically, collects the
loader and libraries resolved by `ldd` for both the test and the verified ORT
library, and runs the same MiniLM and Jina assertions as a non-root user in a
separate `FROM scratch` image with `--network none`. Its model and runtime
assets come from the verified proof cache and are reverified inside the image.
This experimental image is separate from the production image.
The original proof passed the actual offline scratch Docker run in CI at
`f024f15`; the backend test also passed there at `5fc1ca3`. A second workflow
step builds the actual Dockerfile and runs `amux memory models check` with
verified assets, networking disabled and the image's non-root UID. That result
is pending. The collected production runtime filesystem passed locally in an
unprivileged network-isolated Bubblewrap sandbox; this does not prove the
Docker build or image execution.

A host experiment built the proof with the previous Dockerfile's static
linker flags. The linker warned about `dlopen` in static glibc binaries, and
ONNX Runtime initialization segfaulted on that host. The dynamically linked
scratch proof does not make static loading safe. The backend detects and
rejects a static Linux executable before loading the runtime.

## Deployment boundary

Gateway inference removes the need for the ONNX library, VC runtime, and model
files in clients using authenticated gateway memory search. Native startup
recall is not yet wired to that path. Keep inference, tokenization,
ranking, and orchestration in `memory/`; keep SQLite persistence CRUD in
`storage/` and transport adapters thin. A server-only candidate still needs
Linux, macOS, and Windows server feasibility if those platforms remain
supported. The dynamic scratch image's production check remains a release
gate. The updater archive format and limits are unchanged.

This placement does not by itself preserve behavior: prove identical scopes,
model identities, ranking, authorization and failure behavior, and account for
network latency and gateway unavailability. Explicit semantic queries must not
quietly become lexical-only on failure; startup recall follows its established
bounded fail-soft policy. If offline local memory use remains a supported
workflow, server-only execution needs an agreed equivalent or remains an open
product constraint. First-run model downloads need integrity checks, cache
isolation, verified atomic publication, and explicit missing/offline errors;
a clean-install test cannot rely on a developer's or runner's warm cache.
