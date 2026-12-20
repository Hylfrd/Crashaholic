#!/usr/bin/env bash
set -euo pipefail
base="$(cd "$(dirname "$0")" && pwd)"
binary="$base/ctfagent"
if [[ -f "$base/go.mod" ]]; then
    bash "$base/build.sh"
    binary="$base/dist/ctfagent$(go env GOEXE)"
    case "${1:-}" in
        -root|--root|-root=*|--root=*) ;;
        *) set -- -root "$base/runtime" "$@" ;;
    esac
fi
exec "$binary" "$@"
