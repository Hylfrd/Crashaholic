#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"
mkdir -p temp
go build -o ./temp/ctfagent-dev ./cmd/ctfagent
exec ./temp/ctfagent-dev -data "$PWD/data" -addr 127.0.0.1:8787 -proxy 127.0.0.1:8788 "$@"
