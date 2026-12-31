#!/usr/bin/env bash
set -euo pipefail

# Pure Go zero-CGO Linux build (uses pure Go DBus StatusNotifierItem tray + embedded WebUI).
# No libgtk-3-dev or libayatana-appindicator3-dev required; can be cross-compiled from any OS.

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
DIST_DIR="$REPO_ROOT/dist"
mkdir -p "$DIST_DIR"

LDFLAGS="-s -w"
if [[ -n "${RELAY_URL:-}" ]]; then
  LDFLAGS="$LDFLAGS -X clipdrop/desktop/internal/config.BuildDefaultRelayURL=$RELAY_URL"
fi

cd "$REPO_ROOT/desktop"
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="$LDFLAGS" -o "$DIST_DIR/clipdrop-linux-amd64" ./cmd/clipdrop
ls -lh "$DIST_DIR/clipdrop-linux-amd64"
