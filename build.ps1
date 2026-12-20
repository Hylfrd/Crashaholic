param([string]$OutputPath = (Join-Path $PSScriptRoot 'dist/ctfagent.exe'))
$ErrorActionPreference = 'Stop'

$cache = Join-Path $PSScriptRoot 'temp'
$buildEnv = @{
    TEMP = $cache
    TMP = $cache
    TMPDIR = $cache
    GOCACHE = Join-Path $cache 'gocache'
    GOMODCACHE = Join-Path $cache 'gomod'
    GOPATH = Join-Path $cache 'gopath'
}
$saved = @{}
Push-Location -LiteralPath $PSScriptRoot
try {
    [IO.Directory]::CreateDirectory($cache) | Out-Null
    # Go must not treat cached dependencies as packages of this project.
    $boundary = Join-Path $cache 'go.mod'
    if (!(Test-Path -LiteralPath $boundary)) {
        Set-Content -LiteralPath $boundary -Value 'module local.invalid/ctfagent-temp' -Encoding ASCII
    }
    foreach ($name in $buildEnv.Keys) {
        $saved[$name] = [Environment]::GetEnvironmentVariable($name, 'Process')
        [Environment]::SetEnvironmentVariable($name, $buildEnv[$name], 'Process')
    }
    $output = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($OutputPath)
    [IO.Directory]::CreateDirectory([IO.Path]::GetDirectoryName($output)) | Out-Null
    & go build -trimpath -o $output ./cmd/ctfagent
    if ($LASTEXITCODE -ne 0) { throw 'ctfagent build failed' }
} finally {
    foreach ($name in $saved.Keys) {
        [Environment]::SetEnvironmentVariable($name, $saved[$name], 'Process')
    }
    Pop-Location
}
