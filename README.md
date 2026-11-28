# CrossMouse

CrossMouse shares one mouse and keyboard across an arbitrary number of Linux and Windows machines on a LAN. It is a headless Go CLI by default, with an opt-in local web dashboard: no tray icon, no native window, no Python runtime and no third-party Go modules.

Devices form a full TCP mesh with mDNS/DNS-SD discovery. Control moves when the cursor crosses an explicitly configured monitor edge; a handoff carries a token and an ordered path so input and plain-text clipboard travel through the same chain of machines.

## Requirements

- Go 1.23 or newer to build.
- Linux: X11, or a Wayland compositor providing the RemoteDesktop, InputCapture and EIS portals. Portal clipboard needs InputCapture v2.
- Windows: low-level hooks for capture and `SendInput` for injection. Injection into elevated windows may be blocked by UIPI.
- Optional dashboard: a loopback-capable browser (`xdg-open` on Linux, the default URL handler on Windows) and a free local TCP port.

No root privileges, `uinput`, or custom kernel modules are needed.

## Build and test

```bash
go test ./...
go build -o crossmouse ./cmd/crossmouse
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -o crossmouse.exe ./cmd/crossmouse
```

Or use the Makefile:

```bash
make test
make build
make build-linux
make build-windows
```

## Live validation

The tagged tests under `internal/platform` exercise the real X11 and portal code paths; they are excluded from `go test ./...` so ordinary CI needs no display. Run them through the scripts, which start Xvfb when `DISPLAY` is unset and skip with a clear message when a session bus or X server is unavailable:

```bash
make live-x11
make live-wayland
./scripts/live-x11.sh
./scripts/live-wayland.sh

export DISPLAY=:99
go test ./internal/platform -tags live_x11 -run TestLiveX11 -count=1 -v
go test ./internal/platform -tags live_wayland -run TestLiveWayland -count=1 -v
```

Set `XVFB_BIN` if Xvfb is installed outside `PATH`. `live-x11.sh` verifies XTEST injection, RECORD capture, and a cross-connection clipboard round trip; `live-wayland.sh` verifies InputCapture portal version/session creation when the session bus exposes it. Both also smoke-test `--version`, `--init`, `--check` and `--print-layout` with a temporary config. `.github/workflows/build.yml` runs the X11 script under Xvfb, the Wayland script under `dbus-run-session` (the portal test skips if no compositor portal is installed), and the Windows CLI smoke test.

## Configure

Create a config on each device. On a machine with a writable config directory:

```bash
./crossmouse --init
```

That writes the platform's user config directory and generates a device ID and a random shared secret. Copy the **same secret** to every device; keep the generated **device IDs different**. See `config.example.json` for the full schema.

Key fields:

- `device_id`: generated locally; must be unique on the mesh.
- `secret`: shared by all devices, at least 16 characters.
- `listen_port`: TCP/mDNS port, default `52800`.
- `layout_version`: bump on every monitor geometry or neighbour change.
- `monitors`: logical rectangles reported by the OS, with IDs used by neighbours.
- `neighbors`: per monitor ID and edge (`left`, `right`, `top`, `bottom`) → `{device_id, monitor_id}`.
- `clipboard`: enable plain-text clipboard along the current handoff path.
- `debug`: write `debug.log` beside the config file.
- `panic_hotkey`: keys that immediately end a handoff; default `ctrl+alt+shift+q`.
- `portal_token`: optional restore token for a persisted portal session.

CrossMouse adopts live monitor geometry into an empty config and saves it. If geometry changes later, update `monitors`, `neighbors` and `layout_version` on every affected device.

## Run

```bash
./crossmouse --config /path/to/config.json
./crossmouse --check          # validate config and live screen layout
./crossmouse --print-layout   # print the monitor graph as JSON
./crossmouse --debug          # also write debug.log
./crossmouse --version
```

`Ctrl+C` or `SIGTERM` stops cleanly and releases held keys.

## Web dashboard

`--ui` is opt-in; without it CrossMouse stays headless. The dashboard is embedded in the binary, served only on `127.0.0.1`, and opened in the default browser on launch.

```bash
./crossmouse --config /path/to/config.json --ui             # random loopback port
./crossmouse --config /path/to/config.json --ui --ui-port 52801
BROWSER=none ./crossmouse --ui --ui-port 0                  # do not open a browser
```

The startup line prints the chosen address, for example `CrossMouse dashboard: http://127.0.0.1:41235/`. `--ui-port 0` is the default and picks a free port. Pages and APIs are reached through that origin:

| Method | Path | Purpose |
|---|---|---|
| GET | `/api/status` | device ID, platform, active controller, connected peers, link state, handoff state, monitors |
| GET | `/api/config` | current JSON config with secrets masked |
| POST | `/api/config` | validate and save a JSON config; masked secrets keep the existing value |
| GET | `/api/peers` | discovered peers, connection state and layout versions |
| GET | `/api/log?limit=100` | recent debug/event lines with the shared secret redacted |
| POST | `/api/handoff` | `{"device_id":"cm-..."}` starts a handoff over an existing neighbour edge |
| POST | `/api/connection` | `{"action":"connect","role":"listener"}` or `{"action":"disconnect"}`; role is advisory because mesh direction is decided by device ID |
| POST | `/api/debug` | `{"enabled":true}` toggles debug logging |
| GET | `/api/secret` | reveals the shared secret to the token-gated session for View/Copy |
| GET | `/api/topology` | current monitor graph as `{"version":...,"monitors":[...],"neighbors":{...}}` |
| PUT | `/api/topology` | validate and save a monitor graph |

The pages cover status, config, recent events and peers. Config changes are validated before saving, but identity, port, shared secret, monitor and neighbour changes require a restart to affect the running mesh; the dashboard reports `restart_required`.

### Dashboard security

- The listener binds `127.0.0.1` only, never a LAN or wildcard interface. There is no TLS, so do not proxy or forward it.
- Each process generates a random session token. The root page stores it in a `SameSite=Strict` cookie for the embedded frontend; every API request must also send it in `X-CrossMouse-Token`. The token is never put in a URL, config file or log line.
- Requests with a non-loopback `Host` or cross-origin `Origin` are rejected. Responses are `no-store` with a restrictive content security policy.
- The `secret` and `portal_token` fields are masked in the config API and UI, and the shared secret is redacted from event lines. Treat the browser cookie jar as sensitive and delete it when done.
- Set `BROWSER=none` to suppress browser auto-open, which is useful for headless smoke checks.

A loopback smoke check with curl:

```bash
PORT=52801
curl -sS -c cm-ui.cookies "http://127.0.0.1:$PORT/" -o /dev/null
TOKEN=$(awk '$6=="crossmouse_ui" {print $7}' cm-ui.cookies)
curl -sS -H "X-CrossMouse-Token: $TOKEN" "http://127.0.0.1:$PORT/api/status"
curl -sS -o /dev/null -w '%{http_code}\n' "http://127.0.0.1:$PORT/api/status"
rm -f cm-ui.cookies
```

The last request has no token and must print `401`.

## How handoff works

Each device captures local input. When the cursor leaves a monitor through an edge that has a neighbour, the sender releases held keys, opens a handoff token and forwards input to the neighbour. The receiver maps the crossing fraction onto its target monitor, grabs input where the platform allows it, and injects events. Moving back across another configured edge continues the handoff along the path; a panic hotkey or a peer release ends it.

Transport is CrossMouse v2: binary frames with a magic header, HKDF-SHA256 key derivation from the shared secret and a per-connection salt, AES-256-GCM authentication, sequence numbers and a typed JSON payload. It is not compatible with the old Python v1 protocol.

## Packages

- `make build-linux` builds `dist/crossmouse_<version>_amd64.deb` with `dpkg-deb`.
- `make build-windows` builds `dist/crossmouse.exe` on Windows.
- `.github/workflows/build.yml` runs Go tests/vet, live X11 and Wayland checks, the Windows CLI smoke test, and builds both packages.

### Autostart

- Linux: `packaging/enable-autostart.sh` copies the example config to `$XDG_CONFIG_HOME/crossmouse/config.json` when absent, installs `packaging/crossmouse.service` as a systemd user unit and enables it. `packaging/disable-autostart.sh` removes it.
- Windows: `packaging/install-windows.ps1 -Autostart` seeds `%APPDATA%\crossmouse\config.json` and registers a Startup-folder shortcut via `packaging/register-startup.ps1`; `packaging/unregister-startup.ps1` removes it.
- The `.deb` also ships the unit, helper scripts and an example config for new users under `/etc/skel/.config/crossmouse/`.

## Limitations

- No macOS backend; unsupported platforms return a clear error.
- The dashboard has no system tray and no native window in this pass; it is a browser page only. It is local-only, plaintext HTTP, and requires a working platform backend plus a browser handler.
- With `--ui` and without `--debug`, the event log keeps the last 256 lines in memory. Config edits are validated and saved but take effect on the running mesh only after a restart.
- Wayland depends entirely on portal support; compositors without the portals are unsupported.
- Clipboard is plain text only and follows the current handoff path, never the whole mesh.
- Live X11 injection, capture and clipboard are covered by tagged tests under Xvfb; Wayland portal and Windows live paths require a compositor or Windows host and skip elsewhere. The ordinary suite covers protocol, routing and a three-device fake-platform mesh.
