#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/.."
GO=${GO:-go}

if [[ -z "${DBUS_SESSION_BUS_ADDRESS:-}" ]]; then
  echo "SKIP: DBUS_SESSION_BUS_ADDRESS is not set; skipping live Wayland validation" >&2
  exit 0
fi

tmp_dir=""
cleanup() {
  if [[ -n "$tmp_dir" && -d "$tmp_dir" ]]; then
    rm -rf "$tmp_dir"
  fi
}
trap cleanup EXIT

echo "== live Wayland portal session =="
"$GO" test ./internal/platform -tags live_wayland -run TestLiveWayland -count=1 -timeout 120s -v

if [[ -n "${WAYLAND_DISPLAY:-}" ]]; then
  tmp_dir=$(mktemp -d)
  echo "== CLI smoke on Wayland =="
  "$GO" build -o "$tmp_dir/crossmouse" ./cmd/crossmouse
  "$tmp_dir/crossmouse" --version
  "$tmp_dir/crossmouse" --config "$tmp_dir/config.json" --init
  "$tmp_dir/crossmouse" --config "$tmp_dir/config.json" --check
  "$tmp_dir/crossmouse" --config "$tmp_dir/config.json" --print-layout >/dev/null
fi

echo "LIVE_WAYLAND_OK"
