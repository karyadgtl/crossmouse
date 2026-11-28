#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
VERSION="${1:-2.0.0}"
OUT="$ROOT/dist"
PKG="$ROOT/.deb-build/crossmouse"
GO="${GO:-go}"

command -v "$GO" >/dev/null || { echo "go is required" >&2; exit 1; }
command -v dpkg-deb >/dev/null || { echo "dpkg-deb is required" >&2; exit 1; }

rm -rf "$ROOT/.deb-build" "$OUT"
mkdir -p "$PKG/DEBIAN" "$PKG/usr/bin" "$PKG/usr/share/doc/crossmouse" \
         "$PKG/usr/share/applications" "$PKG/etc/crossmouse" "$OUT"

CGO_ENABLED=0 "$GO" build -trimpath -ldflags="-s -w" -o "$PKG/usr/bin/crossmouse" "$ROOT/cmd/crossmouse"
chmod 755 "$PKG/usr/bin/crossmouse"
cp "$ROOT/README.md" "$PKG/usr/share/doc/crossmouse/"
cp "$ROOT/packaging/THIRD_PARTY_LICENSES.md" "$PKG/usr/share/doc/crossmouse/LICENSE"
cp "$ROOT/config.example.json" "$PKG/etc/crossmouse/config.json"
chmod 644 "$PKG/etc/crossmouse/config.json"

cat > "$PKG/DEBIAN/control" <<EOF
Package: crossmouse
Version: $VERSION
Section: utils
Priority: optional
Architecture: amd64
Depends: libc6 (>= 2.17)
Maintainer: CrossMouse <crossmouse@local>
Description: Share one mouse and keyboard across machines over LAN
 CrossMouse is a headless Go CLI that shares one mouse and keyboard
 between Linux and Windows machines using an encrypted peer-to-peer mesh,
 explicit monitor-edge handoff and plain-text clipboard sync.
EOF

cat > "$PKG/usr/share/applications/crossmouse.desktop" <<'EOF'
[Desktop Entry]
Type=Application
Name=CrossMouse
Comment=Share one mouse and keyboard over LAN
Exec=/usr/bin/crossmouse
Terminal=true
Categories=Utility;Network;
EOF

dpkg-deb --root-owner-group --build "$PKG" "$OUT/crossmouse_${VERSION}_amd64.deb"
echo "Built: $OUT/crossmouse_${VERSION}_amd64.deb"
