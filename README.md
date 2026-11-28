# CrossMouse

CrossMouse shares one mouse and keyboard across an arbitrary number of Linux and Windows machines on a LAN. It is a headless Go CLI: no GUI, no tray icon, no Python runtime and no third-party Go modules.

Devices form a full TCP mesh with mDNS/DNS-SD discovery. Control moves when the cursor crosses an explicitly configured monitor edge; a handoff carries a token and an ordered path so input and plain-text clipboard travel through the same chain of machines.

## Requirements

- Go 1.23 or newer to build.
- Linux: X11, or a Wayland compositor providing the RemoteDesktop, InputCapture and EIS portals. Portal clipboard needs InputCapture v2.
- Windows: low-level hooks for capture and `SendInput` for injection. Injection into elevated windows may be blocked by UIPI.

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

## How handoff works

Each device captures local input. When the cursor leaves a monitor through an edge that has a neighbour, the sender releases held keys, opens a handoff token and forwards input to the neighbour. The receiver maps the crossing fraction onto its target monitor, grabs input where the platform allows it, and injects events. Moving back across another configured edge continues the handoff along the path; a panic hotkey or a peer release ends it.

Transport is CrossMouse v2: binary frames with a magic header, HKDF-SHA256 key derivation from the shared secret and a per-connection salt, AES-256-GCM authentication, sequence numbers and a typed JSON payload. It is not compatible with the old Python v1 protocol.

## Packages

- `make build-linux` builds `dist/crossmouse_<version>_amd64.deb` with `dpkg-deb`.
- `make build-windows` builds `dist/crossmouse.exe` on Windows.
- `.github/workflows/build.yml` runs Go tests and builds both packages.

## Limitations

- No macOS backend; unsupported platforms return a clear error.
- Wayland depends entirely on portal support; compositors without the portals are unsupported.
- Clipboard is plain text only and follows the current handoff path, never the whole mesh.
- Input capture is not verified here without live X11/Wayland/Windows sessions; the automated suite covers protocol, routing and a three-device fake-platform mesh.
