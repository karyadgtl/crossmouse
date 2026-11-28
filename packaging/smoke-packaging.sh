#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"

for script in "$ROOT"/packaging/*.sh "$ROOT"/packaging/deb-postinst; do
    bash -n "$script"
done

grep -q 'WantedBy=default.target' "$ROOT/packaging/crossmouse.service"
grep -q 'ExecStart=.*crossmouse --config' "$ROOT/packaging/crossmouse.service"
grep -q 'systemctl --user enable --now' "$ROOT/packaging/enable-autostart.sh"
grep -q 'config.example.json' "$ROOT/packaging/enable-autostart.sh"
grep -q 'usr/lib/systemd/user' "$ROOT/packaging/build-deb.sh"
grep -q 'etc/skel/.config/crossmouse' "$ROOT/packaging/build-deb.sh"
grep -q '_user_config' "$ROOT/config.example.json"

echo "PACKAGING_SMOKE_OK"
