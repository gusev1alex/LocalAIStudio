#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")/.."
OUT_DIR="${LOCALAI_BUILD_DIR:-$PWD/artifacts/v059}"
APP="$OUT_DIR/Local AI Studio.app"
GO_BIN="${GO_BIN:-$(command -v go || echo /opt/homebrew/bin/go)}"

mkdir -p "$APP/Contents/MacOS" "$APP/Contents/Resources"
(cd backend && "$GO_BIN" build -trimpath -o "$APP/Contents/Resources/localai-backend" .)
echo 0.5.9 > "$APP/Contents/Resources/studio-version.txt"
cp desktop/icons/LocalAIStudio.icns "$APP/Contents/Resources/"
cp THIRD_PARTY_NOTICES.md scripts/runtime.py python/worker.py python/voice.py "$APP/Contents/Resources/"
/usr/bin/swiftc -O -framework Metal -framework MetalFX desktop/MetalFXUpscale.swift -o "$APP/Contents/Resources/MetalFXUpscale"
/usr/bin/codesign --force --sign - "$APP/Contents/Resources/MetalFXUpscale"
/usr/bin/swiftc -O desktop/WindowAX.swift -o "$APP/Contents/Resources/WindowAX"
/usr/bin/codesign --force --sign - "$APP/Contents/Resources/WindowAX"
/usr/bin/swiftc -O -framework AppKit -framework WebKit -framework AVFoundation desktop/App.swift desktop/Microphone.swift -o "$APP/Contents/MacOS/LocalAIStudio"
cat > "$APP/Contents/Info.plist" <<'PLIST'
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>CFBundleExecutable</key><string>LocalAIStudio</string>
<key>CFBundleIdentifier</key><string>local.ai.studio.preview</string>
<key>CFBundleIconFile</key><string>LocalAIStudio.icns</string>
<key>CFBundleName</key><string>Local AI Studio</string>
<key>CFBundleDisplayName</key><string>Local AI Studio</string>
<key>CFBundleVersion</key><string>14</string>
<key>CFBundleShortVersionString</key><string>0.5.9</string>
<key>CFBundlePackageType</key><string>APPL</string>
<key>LSMinimumSystemVersion</key><string>14.0</string>
<key>NSMicrophoneUsageDescription</key><string>Распознавание голоса для локального диалога на этом Mac. Запись включается только по вашему запросу.</string>
<key>NSHighResolutionCapable</key><true/>
<key>NSAppTransportSecurity</key><dict><key>NSAllowsLocalNetworking</key><true/></dict>
</dict></plist>
PLIST
/usr/bin/codesign --force --deep --sign - "$APP"
/usr/bin/codesign --verify --deep --strict "$APP"
echo "Built macOS arm64 bundle: $APP"

if command -v zig >/dev/null 2>&1 || [ -x /opt/homebrew/bin/zig ]; then
  ZIG_BIN="$(command -v zig || echo /opt/homebrew/bin/zig)"
  WIN_DIR="$OUT_DIR/windows-amd64/LocalAIStudio"
  mkdir -p "$WIN_DIR/Resources"
  (cd backend && CGO_ENABLED=0 GOOS=windows GOARCH=amd64 "$GO_BIN" build -trimpath -ldflags="-s -w" -o "$WIN_DIR/Resources/localai-backend.exe" .)
  (cd desktop/windows && "$ZIG_BIN" rc /fo "$WIN_DIR/StudioIcon.res" StudioIcon.rc)
  "$ZIG_BIN" cc -target x86_64-windows-gnu -Os -s -Wl,--subsystem,windows desktop/windows/LocalAIStudio.c "$WIN_DIR/StudioIcon.res" -luser32 -lgdi32 -lshell32 -ladvapi32 -o "$WIN_DIR/LocalAIStudio.exe"
  rm "$WIN_DIR/StudioIcon.res"
  echo 0.5.9 > "$WIN_DIR/Resources/studio-version.txt"
  cp THIRD_PARTY_NOTICES.md scripts/runtime.py python/worker.py python/voice.py "$WIN_DIR/Resources/"
  echo "Built Windows x64 bundle: $WIN_DIR"
fi
