# Native inference proof and packaging considerations

Status: a runnable tagged test and CI workflow, validated locally on Linux.
Production backend and model packaging remain undecided. The existing product
minimum remains macOS 12.0. The proof supports a backend decision; a few vectors
do not establish full retrieval parity.

## Candidate and observed evidence

The ignored `target/native-inference` proof runs the pinned MiniLM and Jina ONNX
models with `github.com/sugarme/tokenizer` v0.3.0 and
`github.com/yalue/onnxruntime_go` v1.38.0 / ONNX Runtime 1.31.0. It applies a
model-specific NFD/BERT normalization fix, mean pooling and L2 normalization.
The new tagged test asserts its numerical results. The reference embedding
fixtures were extracted from the pinned `memory` v1.13.11 executable using
synthetic inputs. On the inspected Linux host, ASCII, accented/CJK, and a
256-token truncation fixture differ by at most 1.08e-7 from those references.

A second ignored copy of the same proof, with only the binding/runtime pair
changed to `onnxruntime_go` v1.11.0 and ONNX Runtime 1.18.1, ran both models on
Linux. All three existing reference embedding fixtures reported zero float32
maximum difference. Its Jina single-example logits were approximately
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
12. The two models executed on Linux with this runtime; target execution and
complete retrieval parity still need testing. ONNX Runtime documents the API version
negotiation through [`OrtApiBase.GetApi`](https://onnxruntime.ai/docs/api/c/struct_ort_api_base.html).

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

The corresponding v1.31.0 NuGet SHA-256 is
`7e35fdb4f5adb62f01e60798e2e5ed05108f5fbbe1cca03fbcc37903cf7c5e3b`;
it is useful for reproducing the original Linux experiment, but its macOS
library does not meet the current floor. NuGet's 1.18.1 native RID set includes
Linux x64, macOS ARM64, and Windows x64. This package has no Linux x64
`providers_shared` file; the Windows package contains one. The CPU proof must
verify which files it actually loads on each target rather than assuming they
are interchangeable with GPU-provider packages.

Keep the package's MIT `LICENSE` and `ThirdPartyNotices.txt` with any deployed
runtime. `onnxruntime_go` v1.11.0 is MIT, `sugarme/tokenizer` v0.3.0 is
Apache-2.0, and their transitive module licenses also need inventory. Microsoft's
[Visual C++ redistribution terms](https://learn.microsoft.com/en-us/cpp/windows/latest-supported-vc-redist)
are separate from ONNX Runtime's MIT license and require review before bundling
or distributing the VC runtime. The model files are approximately 90 MB and
151 MB respectively before tokenizers, native libraries, and caches.

## Smallest CI proof

The tagged test in `memory/inference_proof_test.go` uses a small manifest of
immutable URLs, sizes, and SHA-256 values. CI copies the root module files to an
ignored `target/proof.mod` and pins test-only dependencies there, keeping
ordinary `go build ./...` dependency graphs unchanged. It runs only
when an explicit proof job invokes it; no updater or release archive changes
are needed. Fetch the exact package and model files into an isolated CI cache;
validate the package and each extracted/native file as well as all model and
tokenizer hashes on every use, including cache hits. Restrict extracted paths
to the allowlist. Keep synthetic golden vectors and token IDs as small source
fixtures, not the proof's local SQLite database, logs, user data, large model
files, or an installed profile.

Run the same harness natively on Linux x86_64, Windows x86_64, and macOS ARM64,
using the existing runner matrix as a starting point. Each job uses the same
1.18.1 API-18 library and byte-identical model/tokenizer snapshots, an explicit
absolute library path, CPU execution, fixed test data, empty isolated HOME and
model cache, no installed `memory` helper, and fail-closed initialization. It
must emit platform, architecture, runner OS version, binding/runtime versions,
asset hashes, selected tensor names/shapes, and test results without printing
private content. The Go harness should turn the existing print-only code into
assertions and fail on a missing library, bad checksum, invalid tensor or
unsupported model. A cache is a speed optimization, not a source of truth.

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
The candidate binding calls `LoadLibrary` on Windows. An absolute path to the
main DLL does not by itself constrain [dependency lookup](https://learn.microsoft.com/en-us/windows/win32/dlls/dynamic-link-library-search-order).
Before production, verify and test a safe dependency search policy and the
actual loaded module paths; selecting that policy is part of the backend gate.

The Linux x64 runtime depends on the dynamic loader, glibc through 2.27,
`libstdc++.so.6` through GLIBCXX_3.4.22, `libgcc_s`, `libm`, `libdl`, `librt`
and pthread libraries. The current static `scratch` server has none of these.
The Linux proof workflow compiles the tagged test dynamically, collects the
loader and libraries resolved by `ldd` for both the test and the verified ORT
library, and runs the same MiniLM and Jina assertions as a non-root user in a
separate `FROM scratch` image with `--network none`. Its model and runtime
assets come from the verified proof cache and are reverified inside the image.
This experimental image does not modify the production Dockerfile or establish
that an actual packaged server has the right dependencies or notices.
On the development Linux host, the assembled filesystem also passed the same
assertions under an unprivileged Bubblewrap sandbox with a separate network
namespace and non-root UID. Docker daemon access was denied there, so that run
does not establish a successful Docker build or container run; CI runs those.

A host experiment built the older proof with the current Dockerfile's static
linker flags. The linker warned about `dlopen` in static glibc binaries, and
ONNX Runtime initialization segfaulted on that host. The dynamically linked
scratch proof is therefore a separate approach, not evidence that the current
static server can load ONNX Runtime. Verify a future packaged server separately.

## Deployment boundary to evaluate

Server-only inference can remove the ONNX library, VC runtime, and model files
from desktop/headless client installations when clients use the authenticated
gateway for memory search and startup recall. Keep inference, tokenization,
ranking, and orchestration in `memory/`; keep SQLite persistence CRUD in
`storage/` and transport adapters thin. A server-only candidate still needs
Linux, macOS, and Windows server feasibility if those platforms remain
supported; the current static scratch server also needs a deliberate runtime
solution. Do not change the updater archive format as part of this proof.

This placement does not by itself preserve behavior: prove identical scopes,
model identities, ranking, authorization and failure behavior, and account for
network latency and gateway unavailability. Explicit semantic queries must not
quietly become lexical-only on failure; startup recall follows its established
bounded fail-soft policy. If offline local memory use remains a supported
workflow, server-only execution needs an agreed equivalent or remains an open
product constraint. First-run model downloads need integrity checks, cache
isolation, resumable/atomic installation, and explicit missing/offline errors;
a clean-install test cannot rely on a developer's or runner's warm cache.
