$ErrorActionPreference = 'Stop'
$binary = Join-Path $PSScriptRoot 'ctfagent.exe'
$cliArgs = @($args)
if (Test-Path -LiteralPath (Join-Path $PSScriptRoot 'go.mod')) {
    & (Join-Path $PSScriptRoot 'build.ps1')
    $binary = Join-Path $PSScriptRoot 'dist/ctfagent.exe'
    if ($cliArgs.Count -eq 0 -or $cliArgs[0] -notmatch '^--?root(=|$)') {
        $cliArgs = @('-root', (Join-Path $PSScriptRoot 'runtime')) + $cliArgs
    }
}
if (!(Test-Path -LiteralPath $binary -PathType Leaf)) {
    throw 'ctfagent.exe was not found next to the launcher.'
}
& $binary @cliArgs
exit $LASTEXITCODE
