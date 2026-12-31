# Opt-in helper to add a "ClipDrop" shortcut to Windows Explorer's "Send to" menu.
# Usage:
#   pwsh -ExecutionPolicy Bypass -File scripts/install-sendto-windows.ps1 -BinaryPath "C:\path\to\clipdrop-windows-amd64.exe"
#
# To uninstall, delete: $env:APPDATA\Microsoft\Windows\SendTo\ClipDrop.lnk

param(
    [Parameter(Mandatory = $false)]
    [string]$BinaryPath = (Join-Path (Split-Path $PSScriptRoot -Parent) "dist\clipdrop-windows-amd64.exe"),
    [Parameter(Mandatory = $false)]
    [string]$ShortcutName = "ClipDrop"
)

$ErrorActionPreference = "Stop"

if (-not (Test-Path -LiteralPath $BinaryPath)) {
    throw "ClipDrop binary not found at: $BinaryPath"
}

$resolvedBin = (Resolve-Path -LiteralPath $BinaryPath).Path
$sendToDir = [Environment]::GetFolderPath("SendTo")
if (-not (Test-Path -LiteralPath $sendToDir)) {
    throw "Windows SendTo folder not found: $sendToDir"
}

$lnkPath = Join-Path $sendToDir "$ShortcutName.lnk"
$shell = New-Object -ComObject WScript.Shell
$shortcut = $shell.CreateShortcut($lnkPath)
$shortcut.TargetPath = $resolvedBin
$shortcut.WorkingDirectory = Split-Path $resolvedBin -Parent
$shortcut.Description = "Send selected file(s) with ClipDrop"
$shortcut.Save()

Write-Host "Installed SendTo shortcut: $lnkPath -> $resolvedBin"
Write-Host "Note: current desktop CLI accepts file drops in the WebUI; keep ClipDrop running to deliver immediately."
