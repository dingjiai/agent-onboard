//go:build !windows

package gui

import (
	"fmt"
	"os/exec"
	"runtime"
)

func LaunchAppWindow(targetURL string) (func(), error) {
	bin := "xdg-open"
	if runtime.GOOS == "darwin" {
		bin = "open"
	}
	cmd := exec.Command(bin, targetURL)
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("无法打开浏览器窗口（%w），请手动访问：%s", err, targetURL)
	}
	go func() { _ = cmd.Wait() }()
	return func() {}, nil
}
