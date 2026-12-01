$ErrorActionPreference = 'Stop'
$go = (Get-Command go -CommandType Application | Select-Object -First 1).Source
$previousGOOS = $env:GOOS
$previousGOARCH = $env:GOARCH
$previousCGO = $env:CGO_ENABLED
$output = Join-Path $PSScriptRoot '.build/nightride-voice-linux-arm64'

Push-Location -LiteralPath $PSScriptRoot
try {
    $env:GOOS = 'linux'
    $env:GOARCH = 'arm64'
    $env:CGO_ENABLED = '0'
    New-Item -ItemType Directory -Path (Split-Path -Parent $output) -Force | Out-Null
    & $go build -trimpath '-ldflags=-s' -o $output .
    if ($LASTEXITCODE -ne 0) {
        throw "Go build exited with code $LASTEXITCODE."
    }
    Write-Output $output
} finally {
    $env:GOOS = $previousGOOS
    $env:GOARCH = $previousGOARCH
    $env:CGO_ENABLED = $previousCGO
    Pop-Location
}
