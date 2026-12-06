#!/usr/bin/env bash
set -euo pipefail

: "${AMUX_INFERENCE_PROOF_CACHE:?set AMUX_INFERENCE_PROOF_CACHE to the verified asset cache}"
case "$AMUX_INFERENCE_PROOF_CACHE" in /*) ;; *) echo 'asset cache must be absolute' >&2; exit 1;; esac

mkdir -p target
stage=$(mktemp -d "$PWD/target/inference-production-image.XXXXXX")
image="amux-native-inference-proof:${GITHUB_RUN_ID:-local}-$$"
image_built=0
cleanup() {
	if [[ "$image_built" == 1 ]]; then docker image rm "$image" >/dev/null 2>&1 || true; fi
	echo "Production image proof staging directory: $stage"
}
trap cleanup EXIT

manifest=memory/testdata/inference/manifest.json
package=$(jq -er '[.assets[] | select(.name | endswith(".nupkg"))] | if length == 1 then .[0].name else error("expected one runtime package") end' "$manifest")
mkdir -p "$stage/data/.amux/inference/runtime"

# Recreate only the installer-shaped directory from the proof's verified cache.
# The models and package are verified by the tagged proof before this script;
# extracted runtime files and notices are checked again against the manifest.
while IFS=$'\t' read -r name size hash; do
	[ -n "$name" ] || continue
	source="$AMUX_INFERENCE_PROOF_CACHE/$name"
	destination="$stage/data/.amux/inference/$name"
	mkdir -p "$(dirname "$destination")"
	cp "$source" "$destination"
	actual_size=$(wc -c < "$destination" | tr -d ' ')
	actual_hash=$(sha256sum "$destination" | cut -d' ' -f1)
	if [[ "$actual_size" != "$size" || "$actual_hash" != "$hash" ]]; then
		echo "cached inference asset failed verification: $name" >&2
		exit 1
	fi
done < <(jq -r '.assets[] | select(.name | endswith(".nupkg") | not) | [.name, .size, .sha256] | @tsv' "$manifest")

while IFS=$'\t' read -r name size hash; do
	[ -n "$name" ] || continue
	destination="$stage/data/.amux/inference/runtime/$(basename "$name")"
	unzip -p "$AMUX_INFERENCE_PROOF_CACHE/$package" "$name" > "$destination"
	actual_size=$(wc -c < "$destination" | tr -d ' ')
	actual_hash=$(sha256sum "$destination" | cut -d' ' -f1)
	if [[ "$actual_size" != "$size" || "$actual_hash" != "$hash" ]]; then
		echo "runtime package member failed verification: $name" >&2
		exit 1
	fi
done < <(jq -r '(.libraries["linux/amd64"] + .notices)[] | [.name, .size, .sha256] | @tsv' "$manifest")

# This temporary bind mount contains only verified proof assets and must be
# readable by the image's fixed, non-root UID.
chmod -R a+rX "$stage/data/.amux/inference"
chmod 0777 "$stage/data"

docker build -t "$image" .
image_built=1
docker run --rm --network none \
	-v "$stage/data:/data" \
	"$image" memory models check
