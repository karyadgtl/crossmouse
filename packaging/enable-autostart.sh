#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
CONFIG_DIR="${XDG_CONFIG_HOME:-$HOME/.config}/crossmouse"
CONFIG_PATH="$CONFIG_DIR/config.json"
BIN_DIR="$HOME/.local/bin"
BINARY="$BIN_DIR/crossmouse"
SYSTEMD_DIR="${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user"
UNIT="$SYSTEMD_DIR/crossmouse.service"

command -v systemctl >/dev/null || { echo "systemctl is required" >&2; exit 1; }

mkdir -p "$CONFIG_DIR" "$BIN_DIR" "$SYSTEMD_DIR"

if [ ! -f "$CONFIG_PATH" ]; then
    cp "$ROOT/config.example.json" "$CONFIG_PATH"
    chmod 600 "$CONFIG_PATH"
    echo "Created default config: $CONFIG_PATH"
fi

if [ -x /usr/bin/crossmouse ]; then
    cp /usr/bin/crossmouse "$BINARY"
elif [ -x "$ROOT/dist/crossmouse" ]; then
    cp "$ROOT/dist/crossmouse" "$BINARY"
else
    echo "Build first or install the package: crossmouse binary not found" >&2
    exit 1
fi
chmod 755 "$BINARY"

cp "$ROOT/packaging/crossmouse.service" "$UNIT"
systemctl --user daemon-reload
systemctl --user enable --now crossmouse.service

echo "Enabled autostart: $UNIT"
echo "Config: $CONFIG_PATH"
