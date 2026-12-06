#!/bin/sh
set -eu

binary=${1:?usage: collect-linux-runtime.sh BINARY OUTPUT_ROOT}
output=${2:?usage: collect-linux-runtime.sh BINARY OUTPUT_ROOT}
script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
temporary=$(mktemp -d)
cleanup() {
	rm -f "$temporary/ldd" "$temporary/paths" "$temporary/unique-paths"
	rmdir "$temporary"
}
trap cleanup EXIT
paths="$temporary/paths"
: > "$paths"
mkdir -p "$output"

collect_ldd() {
	ldd "$1" > "$temporary/ldd"
	if grep -q 'not found' "$temporary/ldd"; then
		cat "$temporary/ldd" >&2
		echo "unresolved shared dependency for $1" >&2
		exit 1
	fi
	awk '$2 == "=>" && $3 ~ /^\// {print $3} $1 ~ /^\// {print $1}' "$temporary/ldd" >> "$paths"
}

collect_ldd "$binary"
while IFS= read -r name; do
	case "$name" in ''|'#'*) continue ;; esac
	path=$(ldconfig -p | awk -v name="$name" '$1 == name {print $NF; exit}')
	if [ -z "$path" ] || [ ! -e "$path" ]; then
		echo "required ONNX Runtime dependency is unavailable in builder: $name" >&2
		exit 1
	fi
	printf '%s\n' "$path" >> "$paths"
	collect_ldd "$path"
done < "$script_dir/linux-ort-needed-libraries.txt"

sort -u "$paths" > "$temporary/unique-paths"
while IFS= read -r path; do
	[ -e "$path" ] || { echo "resolved dependency disappeared: $path" >&2; exit 1; }
	cp --parents -L "$path" "$output"
	resolved=$(readlink -f "$path")
	owner=$({ dpkg-query -S "$path" "$resolved" 2>/dev/null || true; } | awk '$1 ~ /:$/ && substr($2, 1, 1) == "/" { sub(/:$/, "", $1); print $1; exit }' | cut -d: -f1)
	if [ -z "$owner" ] || [ ! -f "/usr/share/doc/$owner/copyright" ]; then
		echo "cannot locate package copyright for $path" >&2
		exit 1
	fi
	mkdir -p "$output/usr/share/licenses/amux/system"
	cp "/usr/share/doc/$owner/copyright" "$output/usr/share/licenses/amux/system/$owner-copyright"
done < "$temporary/unique-paths"

# Debian package copyrights refer to these shared license texts.
cp -aL /usr/share/common-licenses "$output/usr/share/"

if [ -f /usr/share/doc/ca-certificates/copyright ]; then
	mkdir -p "$output/usr/share/licenses/amux/system"
	cp /usr/share/doc/ca-certificates/copyright "$output/usr/share/licenses/amux/system/ca-certificates-copyright"
fi
