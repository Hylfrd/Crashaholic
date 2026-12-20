param([string]$OutputPath = (Join-Path $PSScriptRoot '.dev/ctfagent-next.exe'))
$ErrorActionPreference = 'Stop'
Push-Location -LiteralPath $PSScriptRoot
try {
    $version = (Get-Content -LiteralPath VERSION -Raw).Trim()
    $sourceId = & node scripts/build-state.mjs id
    if ($LASTEXITCODE -ne 0 -or !$sourceId) { throw 'Cannot determine source ID.' }
    $goPath = Join-Path $PSScriptRoot '.dev/runtime/go/bin/go.exe'
    if (!(Test-Path -LiteralPath $goPath)) { $goPath = (Get-Command go.exe).Source }
    & $goPath build -buildvcs=false -ldflags "-s -w -X main.version=$version -X main.buildID=$sourceId" -o $OutputPath ./cmd/ctfagent
    if ($LASTEXITCODE -ne 0) { throw 'Backend build failed.' }
    & node scripts/build-state.mjs write $OutputPath $sourceId
    if ($LASTEXITCODE -ne 0) { throw 'Cannot verify build metadata.' }
} finally {
    Pop-Location
}
