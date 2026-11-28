#!/usr/bin/env bash
set -euo pipefail

SYSTEMD_DIR="${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user"
UNIT="$SYSTEMD_DIR/crossmouse.service"

if command -v systemctl >/dev/null; then
    systemctl --user disable --now crossmouse.service 2>/dev/null || true
fi
rm -f "$UNIT"
if command -v systemctl >/dev/null; then
    systemctl --user daemon-reload
fi

echo "Disabled autostart: $UNIT"
