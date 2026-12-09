//go:build !windows

package gui

import (
	"fmt"
	"os/exec"
	"runtime"
)

// LaunchAppWindow opens targetURL in the platform default browser on macOS/Linux.
func LaunchAppWindow(targetURL string) (func(), error) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", targetURL)
	default:
		cmd = exec.Command("xdg-open", targetURL)
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("无法打开浏览器窗口（%w），请手动访问：%s", err, targetURL)
	}
	return func() {}, nil
}
