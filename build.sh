#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"
mkdir -p temp dist
# Keep downloaded module sources outside this module's package pattern.
if [[ ! -f temp/go.mod ]]; then
    printf '%s\n' 'module local.invalid/ctfagent-temp' > temp/go.mod
fi
export TMPDIR="$PWD/temp"
export GOCACHE="$TMPDIR/gocache" GOMODCACHE="$TMPDIR/gomod" GOPATH="$TMPDIR/gopath"
go build -trimpath -o ./dist/ctfagent ./cmd/ctfagent
