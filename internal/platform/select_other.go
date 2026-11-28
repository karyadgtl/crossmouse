//go:build !linux && !windows

package platform

func New() (Platform, error) {
	return nil, &UnsupportedCompositorError{Detail: "CrossMouse supports Linux and Windows only"}
}
