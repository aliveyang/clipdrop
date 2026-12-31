param(
    [string]$RelayURL = ""
)

$ErrorActionPreference = "Stop"
$RepoRoot = Resolve-Path (Join-Path $PSScriptRoot "..")
$DistDir = Join-Path $RepoRoot "dist"
New-Item -ItemType Directory -Force -Path $DistDir | Out-Null

$OutFile = Join-Path $DistDir "clipdrop-windows-amd64.exe"
$LdFlags = "-s -w -H=windowsgui"
if ($RelayURL -ne "") {
    $LdFlags = "$LdFlags -X clipdrop/desktop/internal/config.BuildDefaultRelayURL=$RelayURL"
}

Push-Location (Join-Path $RepoRoot "desktop")
try {
    $env:GOOS = "windows"
    $env:GOARCH = "amd64"
    $env:CGO_ENABLED = "0"
    go build -trimpath -ldflags "$LdFlags" -o $OutFile ./cmd/clipdrop
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
} finally {
    Pop-Location
}

$SizeMB = [Math]::Round((Get-Item $OutFile).Length / 1MB, 2)
Write-Host "Built $OutFile ($SizeMB MB, GUI zero-CGO)"
