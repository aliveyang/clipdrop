#!/usr/bin/env bash
set -euo pipefail

# Build Linux binary inside WSL2 / Docker / Linux CI (NOT pure cross-compile from PowerShell).
# For GUI systray builds with fyne.io/systray, install:
#   sudo apt-get install -y libgtk-3-dev libayatana-appindicator3-dev pkg-config
# Note: GNOME Wayland requires the "AppIndicator and KStatusNotifierItem Support" extension
# (enabled by default on Ubuntu 22.04/24.04).

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
DIST_DIR="$REPO_ROOT/dist"
mkdir -p "$DIST_DIR"

cd "$REPO_ROOT/desktop"
GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o "$DIST_DIR/clipdrop-linux-amd64" ./cmd/clipdrop
ls -lh "$DIST_DIR/clipdrop-linux-amd64"
