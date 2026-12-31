#!/usr/bin/env bash
set -euo pipefail

# Build native macOS ClipDrop.app bundle (Universal arm64 + x86_64 by default)
# plus drag-to-Applications .dmg and .zip archives.
# Must be run on macOS (local Mac or GitHub Actions macos-14 runner) because it
# compiles native Objective-C / AppKit / NSPasteboard / UserNotifications via CGO.

if [[ "$(uname -s)" != "Darwin" ]]; then
  echo "error: scripts/build-macos.sh must run on macOS (detected $(uname -s))" >&2
  exit 1
fi

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
DIST_DIR="$REPO_ROOT/dist"
ARCH="${ARCH:-arm64}" # arm64 | amd64 | universal
VERSION="${VERSION:-0.3.0}"
BUNDLE_ID="${BUNDLE_ID:-com.clipdrop.desktop}"
CODESIGN_IDENTITY="${CODESIGN_IDENTITY:--}"
SKIP_DMG="${SKIP_DMG:-0}"

export MACOSX_DEPLOYMENT_TARGET="${MACOSX_DEPLOYMENT_TARGET:-12.0}"

mkdir -p "$DIST_DIR"
WORK_DIR="$(mktemp -d "${TMPDIR:-/tmp}/clipdrop-macos-build.XXXXXX")"
trap 'rm -rf "$WORK_DIR"' EXIT

LDFLAGS="-s -w"
if [[ -n "${RELAY_URL:-}" ]]; then
  LDFLAGS="$LDFLAGS -X clipdrop/desktop/internal/config.BuildDefaultRelayURL=$RELAY_URL"
fi

build_arch() {
  local goarch="$1"
  local out="$2"
  echo "==> Building darwin/$goarch (CGO_ENABLED=1, minos=$MACOSX_DEPLOYMENT_TARGET)..."
  (
    cd "$REPO_ROOT/desktop"
    # Embed -mmacosx-version-min in CGO_CFLAGS/CGO_LDFLAGS so Go's build cache ActionID
    # hashes the deployment target and linked Mach-O slices always record minos=$MACOSX_DEPLOYMENT_TARGET.
    CGO_ENABLED=1 \
      GOOS=darwin \
      GOARCH="$goarch" \
      CGO_CFLAGS="${CGO_CFLAGS:-} -mmacosx-version-min=${MACOSX_DEPLOYMENT_TARGET}" \
      CGO_LDFLAGS="${CGO_LDFLAGS:-} -mmacosx-version-min=${MACOSX_DEPLOYMENT_TARGET}" \
      go build -trimpath -ldflags="$LDFLAGS" -o "$out" ./cmd/clipdrop
  )
}

BIN_FINAL="$WORK_DIR/ClipDrop"
case "$ARCH" in
  universal)
    build_arch arm64 "$WORK_DIR/ClipDrop-arm64"
    build_arch amd64 "$WORK_DIR/ClipDrop-amd64"
    echo "==> Creating Universal Binary with lipo..."
    lipo -create -output "$BIN_FINAL" "$WORK_DIR/ClipDrop-arm64" "$WORK_DIR/ClipDrop-amd64"
    ;;
  arm64|amd64)
    build_arch "$ARCH" "$BIN_FINAL"
    ;;
  *)
    echo "error: unsupported ARCH='$ARCH' (expected universal, arm64, or amd64)" >&2
    exit 1
    ;;
esac

lipo -info "$BIN_FINAL"

echo "==> Generating AppIcon.icns..."
ICON_PNG="$WORK_DIR/AppIcon-1024.png"
ICONSET_DIR="$WORK_DIR/AppIcon.iconset"
ICNS_PATH="$WORK_DIR/AppIcon.icns"
mkdir -p "$ICONSET_DIR"
(
  cd "$REPO_ROOT"
  go run scripts/gen-macos-icon.go -out "$ICON_PNG"
)
for sz in 16 32 128 256 512; do
  sips -z "$sz" "$sz" "$ICON_PNG" --out "$ICONSET_DIR/icon_${sz}x${sz}.png" >/dev/null
  dbl=$((sz * 2))
  sips -z "$dbl" "$dbl" "$ICON_PNG" --out "$ICONSET_DIR/icon_${sz}x${sz}@2x.png" >/dev/null
done
iconutil -c icns "$ICONSET_DIR" -o "$ICNS_PATH"

APP_DIR="$DIST_DIR/ClipDrop.app"
echo "==> Assembling $APP_DIR..."
rm -rf "$APP_DIR"
mkdir -p "$APP_DIR/Contents/MacOS" "$APP_DIR/Contents/Resources"
cp "$BIN_FINAL" "$APP_DIR/Contents/MacOS/ClipDrop"
chmod +x "$APP_DIR/Contents/MacOS/ClipDrop"
cp "$ICNS_PATH" "$APP_DIR/Contents/Resources/AppIcon.icns"

cat > "$APP_DIR/Contents/Info.plist" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>CFBundleDevelopmentRegion</key>
	<string>zh_CN</string>
	<key>CFBundleDisplayName</key>
	<string>跨端快投</string>
	<key>CFBundleExecutable</key>
	<string>ClipDrop</string>
	<key>CFBundleIconFile</key>
	<string>AppIcon</string>
	<key>CFBundleIdentifier</key>
	<string>${BUNDLE_ID}</string>
	<key>CFBundleInfoDictionaryVersion</key>
	<string>6.0</string>
	<key>CFBundleName</key>
	<string>ClipDrop</string>
	<key>CFBundlePackageType</key>
	<string>APPL</string>
	<key>CFBundleShortVersionString</key>
	<string>${VERSION}</string>
	<key>CFBundleVersion</key>
	<string>${VERSION}</string>
	<key>LSMinimumSystemVersion</key>
	<string>${MACOSX_DEPLOYMENT_TARGET}</string>
	<key>LSUIElement</key>
	<true/>
	<key>NSHighResolutionCapable</key>
	<true/>
	<key>NSAppTransportSecurity</key>
	<dict>
		<key>NSAllowsLocalNetworking</key>
		<true/>
	</dict>
</dict>
</plist>
EOF

plutil -lint "$APP_DIR/Contents/Info.plist"

echo "==> Signing $APP_DIR (identity: $CODESIGN_IDENTITY)..."
if [[ "$CODESIGN_IDENTITY" == "-" ]]; then
  codesign --force --sign - "$APP_DIR/Contents/MacOS/ClipDrop"
  codesign --force --sign - "$APP_DIR"
else
  codesign --force --timestamp --options runtime --sign "$CODESIGN_IDENTITY" "$APP_DIR/Contents/MacOS/ClipDrop"
  codesign --force --timestamp --options runtime --sign "$CODESIGN_IDENTITY" "$APP_DIR"
fi
codesign --verify --deep --strict --verbose=2 "$APP_DIR"

ZIP_OUT="$DIST_DIR/ClipDrop-macos-${ARCH}.zip"
echo "==> Packaging $ZIP_OUT..."
rm -f "$ZIP_OUT"
ditto -c -k --sequesterRsrc --keepParent "$APP_DIR" "$ZIP_OUT"

if [[ "$SKIP_DMG" != "1" ]]; then
  DMG_STAGE="$WORK_DIR/dmg-stage"
  DMG_OUT="$DIST_DIR/ClipDrop-macos-${ARCH}.dmg"
  echo "==> Packaging $DMG_OUT..."
  mkdir -p "$DMG_STAGE"
  ditto "$APP_DIR" "$DMG_STAGE/ClipDrop.app"
  ln -s /Applications "$DMG_STAGE/Applications"
  rm -f "$DMG_OUT"

  # Retry hdiutil create to absorb transient Spotlight (mds_stores) "Resource busy" locks on CI runners.
  for attempt in 1 2 3; do
    if hdiutil create \
      -volname "ClipDrop" \
      -srcfolder "$DMG_STAGE" \
      -ov \
      -format UDZO \
      "$DMG_OUT"; then
      break
    fi
    if [[ "$attempt" -eq 3 ]]; then
      echo "error: hdiutil create failed after 3 attempts" >&2
      exit 1
    fi
    echo "hdiutil busy (attempt $attempt), retrying in 3s..."
    sleep 3
  done
fi

ls -lh "$DIST_DIR"/ClipDrop-macos-"${ARCH}".*
