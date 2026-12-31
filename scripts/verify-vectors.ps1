$ErrorActionPreference = "Stop"
$RepoRoot = Resolve-Path (Join-Path $PSScriptRoot "..")

Write-Host "[1/2] Verifying M0 vectors with Node.js Web Crypto API..."
node (Join-Path $RepoRoot "scripts\verify-vectors.mjs")
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

if (Get-Command go -ErrorAction SilentlyContinue) {
    Write-Host "[2/2] Verifying M0 vectors with Go stdlib crypto/aes + cipher.NewGCM..."
    Push-Location (Join-Path $RepoRoot "desktop")
    try {
        go test -v ./internal/protocol/...
        if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
    } finally {
        Pop-Location
    }
} else {
    Write-Warning "Go not installed; skipped Go vector verification."
}

Write-Host "ALL_M0_VECTOR_CHECKS_PASSED"
