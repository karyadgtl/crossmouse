package ui

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
)

func OpenBrowser(rawURL string) error {
	if os.Getenv("BROWSER") == "none" {
		return nil
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "linux":
		cmd = exec.Command("xdg-open", rawURL)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", rawURL)
	default:
		return fmt.Errorf("automatic browser launch is unavailable on %s", runtime.GOOS)
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}
