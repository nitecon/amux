#!/usr/bin/env bash
set -euo pipefail

# Run after the tagged proof has populated and verified this cache.
: "${AMUX_INFERENCE_PROOF_CACHE:?set AMUX_INFERENCE_PROOF_CACHE to the verified absolute asset cache}"
case "$AMUX_INFERENCE_PROOF_CACHE" in /*) ;; *) echo 'asset cache must be absolute' >&2; exit 1;; esac
mode="${1:-run}"
if [[ "$mode" != run && "$mode" != --prepare-only ]]; then
  echo 'usage: scripts/inference-proof-scratch.sh [--prepare-only]' >&2
  exit 2
fi
mkdir -p target
stage="$(mktemp -d "$PWD/target/inference-scratch.XXXXXX")"
image="amux-inference-proof:${GITHUB_RUN_ID:-local}-$$"
image_built=0
cleanup() {
  if [[ "$image_built" == 1 ]]; then docker image rm "$image" >/dev/null 2>&1 || true; fi
  echo "Scratch proof staging directory: $stage"
}
trap cleanup EXIT

mkdir -p "$stage/rootfs/tmp" "$stage/assets" "$stage/testdata"
chmod 1777 "$stage/rootfs/tmp"
cp -a "$AMUX_INFERENCE_PROOF_CACHE"/. "$stage/assets/"
cp -a memory/testdata/inference "$stage/testdata/"
# The download cache may be owner-only; only this disposable image copy must be
# readable and traversable by the non-root container user.
chmod -R a+rX "$stage/assets" "$stage/testdata"
CGO_ENABLED=1 go test -c -modfile=target/proof.mod -mod=mod -tags inferenceproof -o "$stage/proof.test" ./memory

# The runtime test validates the complete NuGet and extracted library. Check the
# extracted bytes here too before using ldd to collect the same ELF dependencies.
manifest="$stage/testdata/inference/manifest.json"
package="$(jq -er '[.assets[] | select(.name | endswith(".nupkg"))] | if length == 1 then .[0].name else error("expected one runtime package") end' "$manifest")"
member="$(jq -er '.libraries["linux/amd64"] | if length == 1 then .[0].name else error("expected one Linux library") end' "$manifest")"
checksum="$(jq -er '.libraries["linux/amd64"] | if length == 1 then .[0].sha256 else error("expected one Linux library") end' "$manifest")"
unzip -p "$stage/assets/$package" "$member" > "$stage/ort.so"
printf '%s  %s\n' "$checksum" "$stage/ort.so" | sha256sum -c -
ldd "$stage/proof.test" > "$stage/ldd-test.txt"
ldd "$stage/ort.so" > "$stage/ldd-ort.txt"
cat "$stage/ldd-test.txt" "$stage/ldd-ort.txt"
if grep -q 'not found' "$stage/ldd-test.txt" "$stage/ldd-ort.txt"; then
  echo 'inference proof has unresolved shared dependencies' >&2
  exit 1
fi
awk '$2 == "=>" && $3 ~ /^\// {print $3} $1 ~ /^\// {print $1}' "$stage/ldd-test.txt" "$stage/ldd-ort.txt" | sort -u > "$stage/dependencies.txt"
if [[ ! -s "$stage/dependencies.txt" ]]; then echo 'no shared dependencies resolved' >&2; exit 1; fi
while IFS= read -r library; do
  cp --parents -L "$library" "$stage/rootfs/"
done < "$stage/dependencies.txt"

# Validate the compiled test executable itself against the staged cache before
# trying the container; the test rechecks all hashes on every invocation.
(cd memory && AMUX_INFERENCE_PROOF_CACHE="$stage/assets" "$stage/proof.test" -test.run '^TestInference(Proof|Runtime)$' -test.v -test.timeout 20m)
if [[ "$mode" == --prepare-only ]]; then exit 0; fi

cat > "$stage/Dockerfile" <<'DOCKERFILE'
FROM scratch
COPY rootfs/ /
COPY proof.test /proof/memory/proof.test
COPY testdata/ /proof/memory/testdata/
COPY assets/ /proof/assets/
USER 65532:65532
WORKDIR /proof/memory
ENV HOME=/tmp TMPDIR=/tmp AMUX_INFERENCE_PROOF_CACHE=/proof/assets
ENTRYPOINT ["/proof/memory/proof.test", "-test.run=^TestInference(Proof|Runtime)$", "-test.v", "-test.timeout=20m"]
DOCKERFILE
docker build -t "$image" "$stage"
image_built=1
docker run --rm --network none "$image"
