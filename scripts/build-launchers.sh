#!/bin/sh
set -eu

output=${1:?usage: build-launchers.sh OUTPUT [VERSION] [SUFFIX]}
version=${2-}
suffix=${3-}
go_command=${GO:-go}

ldflags=
if [ -n "$version" ]; then
    ldflags="-s -w -X main.version=$version"
fi
if [ "$("$go_command" env GOOS)" = windows ]; then
    # One Windows binary serves the desktop, server, and client, so it uses
    # the GUI subsystem and never opens a console window.
    suffix=.exe
    ldflags="-H=windowsgui${ldflags:+ $ldflags}"
fi

mkdir -p "$output"
CGO_ENABLED=1 "$go_command" build -trimpath -tags desktop -ldflags "$ldflags" -o "$output/amux$suffix" ./cmd
