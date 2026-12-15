#!/bin/sh
set -eu

output=${1:?usage: build-launchers.sh OUTPUT [VERSION] [SUFFIX]}
version=${2-}
suffix=${3-}
go_command=${GO:-go}
target_os=$("$go_command" env GOOS)

ldflags=
if [ -n "$version" ]; then
    ldflags="-s -w -X main.version=$version"
fi
if [ "$target_os" = windows ]; then
    suffix=.exe
fi

build_launcher() {
    CGO_ENABLED=1 "$go_command" build -trimpath -tags desktop -ldflags "$1" -o "$2" ./cmd
}

mkdir -p "$output"
cli="$output/amux$suffix"
desktop="$output/amux-desktop$suffix"
build_launcher "$ldflags" "$cli"
if [ "$target_os" = windows ]; then
    build_launcher "-H=windowsgui${ldflags:+ $ldflags}" "$desktop"
else
    cp "$cli" "$desktop"
fi
