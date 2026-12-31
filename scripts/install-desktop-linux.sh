#!/usr/bin/env bash
# Opt-in helper to add a ClipDrop desktop entry for Linux file managers ("Open With" / app menu).
# Usage:
#   bash scripts/install-desktop-linux.sh [path/to/clipdrop-linux-amd64]
#
# To uninstall, remove: ~/.local/share/applications/clipdrop-share.desktop

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
DEFAULT_BIN="$(cd "$SCRIPT_DIR/.." && pwd)/dist/clipdrop-linux-amd64"
BIN_PATH="${1:-$DEFAULT_BIN}"

if [[ ! -x "$BIN_PATH" ]]; then
  echo "Error: executable ClipDrop binary not found at: $BIN_PATH" >&2
  echo "Pass the binary path explicitly: bash scripts/install-desktop-linux.sh /path/to/clipdrop-linux-amd64" >&2
  exit 1
fi

ABS_BIN="$(readlink -f "$BIN_PATH")"
APP_DIR="${XDG_DATA_HOME:-$HOME/.local/share}/applications"
DESKTOP_FILE="$APP_DIR/clipdrop-share.desktop"

mkdir -p "$APP_DIR"
cat > "$DESKTOP_FILE" <<EOF
[Desktop Entry]
Type=Application
Name=ClipDrop (跨端快投)
Comment=Send files and clipboard text across devices
Exec="$ABS_BIN" %F
Terminal=false
Categories=Utility;Network;
MimeType=application/octet-stream;text/plain;
NoDisplay=false
EOF

chmod 644 "$DESKTOP_FILE"
if command -v update-desktop-database >/dev/null 2>&1; then
  update-desktop-database "$APP_DIR" >/dev/null 2>&1 || true
fi

echo "Installed desktop entry: $DESKTOP_FILE -> $ABS_BIN"
