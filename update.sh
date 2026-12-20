#!/usr/bin/env bash
# Stop the launcher/service first. A failed build leaves the installed binary intact.
set -euo pipefail
cd "$(dirname "$0")"
mkdir -p .ctfagent-run
mkdir .ctfagent-run/lock 2>/dev/null || { echo 'Stop the launcher before updating (lock exists).' >&2; exit 1; }
trap 'rmdir .ctfagent-run/lock' EXIT
prtseek_OUTPUT="$PWD/ctfagent-next" bash ./build.sh
node scripts/build-state.mjs check ./ctfagent-next
if [ -f ./ctfagent ]; then cp ./ctfagent ./ctfagent.previous; fi
mv ./ctfagent-next ./ctfagent
mv ./ctfagent-next.build.json ./ctfagent.build.json
echo 'Installed current build. Start with ./start.sh (or restart your service).'
