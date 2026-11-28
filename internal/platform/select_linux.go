//go:build linux

package platform

import (
	"fmt"
	"os"
	"strings"
)

// New selects the backend at runtime from the session environment. Wayland
// is portal-only; there is no evdev/uinput fallback.
func New() (Platform, error) {
	session := strings.ToLower(strings.TrimSpace(os.Getenv("XDG_SESSION_TYPE")))
	waylandDisplay := strings.TrimSpace(os.Getenv("WAYLAND_DISPLAY"))
	display := strings.TrimSpace(os.Getenv("DISPLAY"))
	switch {
	case session == "wayland" || (waylandDisplay != "" && session != "x11"):
		return newWaylandPlatform()
	case session == "x11" || display != "":
		return newX11Platform()
	default:
		return nil, &UnsupportedCompositorError{
			Detail: fmt.Sprintf("no X11 DISPLAY or Wayland session detected (XDG_SESSION_TYPE=%q)", session),
		}
	}
}
