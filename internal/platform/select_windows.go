//go:build windows

package platform

func New() (Platform, error) { return newWindowsPlatform() }
