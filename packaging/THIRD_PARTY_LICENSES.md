# Third-party licence notices

CrossMouse has no third-party Go module dependencies. It builds against the Go standard library only.

The Linux Wayland backend speaks the public D-Bus portal and EIS wire protocols; it does not bundle libei or any portal implementation. The X11 and Windows backends call operating-system APIs directly.

Protocol documents consulted during development are published by the XDG Desktop Portal and libei projects under their respective open licences; none of their source code is vendored here.
