#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/.."
GO=${GO:-go}

display=${DISPLAY:-}
xvfb_pid=""
cleanup() {
  if [[ -n "$xvfb_pid" ]]; then
    kill "$xvfb_pid" 2>/dev/null || true
  fi
  if [[ -n "${tmp_dir:-}" && -d "$tmp_dir" ]]; then
    rm -rf "$tmp_dir"
  fi
}
trap cleanup EXIT

if [[ -z "$display" ]]; then
  if command -v Xvfb >/dev/null 2>&1; then
    xvfb_bin=$(command -v Xvfb)
  elif [[ -n "${XVFB_BIN:-}" && -x "$XVFB_BIN" ]]; then
    xvfb_bin=$XVFB_BIN
  else
    echo "SKIP: DISPLAY is not set and Xvfb is not available; skipping live X11 validation" >&2
    exit 0
  fi
  display=:99
  "$xvfb_bin" "$display" -screen 0 1024x768x24 -nolisten tcp >"${TMPDIR:-/tmp}/crossmouse-xvfb.log" 2>&1 &
  xvfb_pid=$!
  sleep 1
fi

export DISPLAY="$display"
echo "== unit tests =="
"$GO" test ./... -timeout 120s
echo "== live X11 injection, capture and clipboard =="
"$GO" test ./internal/platform -tags live_x11 -run TestLiveX11 -count=1 -timeout 120s -v

tmp_dir=$(mktemp -d)
echo "== CLI smoke on X11 =="
"$GO" build -o "$tmp_dir/crossmouse" ./cmd/crossmouse
"$tmp_dir/crossmouse" --version
"$tmp_dir/crossmouse" --config "$tmp_dir/config.json" --init
"$tmp_dir/crossmouse" --config "$tmp_dir/config.json" --check
"$tmp_dir/crossmouse" --config "$tmp_dir/config.json" --print-layout >/dev/null
echo "LIVE_X11_OK"
