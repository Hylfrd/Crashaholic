#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"
mkdir -p temp dist
# Keep downloaded module sources outside this module's package pattern.
if [[ ! -f temp/go.mod ]]; then
    printf '%s\n' 'module local.invalid/ctfagent-temp' > temp/go.mod
fi
cache="$PWD/temp"
if command -v cygpath >/dev/null 2>&1; then
    cache="$(cygpath -m "$cache")"
fi
export TEMP="$cache" TMP="$cache" TMPDIR="$cache"
export GOCACHE="$cache/gocache" GOMODCACHE="$cache/gomod" GOPATH="$cache/gopath"
go build -trimpath -o "./dist/ctfagent$(go env GOEXE)" ./cmd/ctfagent
