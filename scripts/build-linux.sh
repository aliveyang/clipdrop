#!/usr/bin/env bash
set -euo pipefail

# Pure Go zero-CGO Linux build (uses pure Go DBus StatusNotifierItem tray + embedded WebUI).
# No libgtk-3-dev or libayatana-appindicator3-dev required; can be cross-compiled from any OS.

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
DIST_DIR="$REPO_ROOT/dist"
ARCH="${ARCH:-amd64}" # amd64 | arm64

case "$ARCH" in
  amd64|arm64) ;;
  *)
    echo "error: unsupported ARCH='$ARCH' (expected amd64 or arm64)" >&2
    exit 1
    ;;
esac

mkdir -p "$DIST_DIR"

LDFLAGS="-s -w"
if [[ -n "${RELAY_URL:-}" ]]; then
  LDFLAGS="$LDFLAGS -X clipdrop/desktop/internal/config.BuildDefaultRelayURL=$RELAY_URL"
fi

OUT_FILE="$DIST_DIR/clipdrop-linux-${ARCH}"
cd "$REPO_ROOT/desktop"
CGO_ENABLED=0 GOOS=linux GOARCH="$ARCH" go build -trimpath -ldflags="$LDFLAGS" -o "$OUT_FILE" ./cmd/clipdrop
ls -lh "$OUT_FILE"
