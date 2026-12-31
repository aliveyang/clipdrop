param(
    [string]$RelayURL = "",
    [ValidateSet("amd64", "arm64")]
    [string]$Arch = "amd64"
)

$ErrorActionPreference = "Stop"
$RepoRoot = Resolve-Path (Join-Path $PSScriptRoot "..")
$DistDir = Join-Path $RepoRoot "dist"
New-Item -ItemType Directory -Force -Path $DistDir | Out-Null

$OutFile = Join-Path $DistDir "clipdrop-windows-$Arch.exe"
$LdFlags = "-s -w -H=windowsgui"
if ($RelayURL -ne "") {
    $LdFlags = "$LdFlags -X clipdrop/desktop/internal/config.BuildDefaultRelayURL=$RelayURL"
}

Push-Location (Join-Path $RepoRoot "desktop")
try {
    $env:GOOS = "windows"
    $env:GOARCH = $Arch
    $env:CGO_ENABLED = "0"
    go build -trimpath -ldflags "$LdFlags" -o $OutFile ./cmd/clipdrop
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
} finally {
    Remove-Item Env:GOOS, Env:GOARCH, Env:CGO_ENABLED -ErrorAction SilentlyContinue
    Pop-Location
}

$SizeMB = [Math]::Round((Get-Item $OutFile).Length / 1MB, 2)
Write-Host "Built $OutFile ($SizeMB MB, GUI zero-CGO, windows/$Arch)"
