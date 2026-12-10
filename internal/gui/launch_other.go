//go:build !windows

package gui

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/dingjiai/agent-onboard/internal/i18n"
)

func LaunchAppWindow(targetURL string) (func(), error) {
	if runtime.GOOS == "linux" && strings.TrimSpace(os.Getenv("DISPLAY")) == "" && strings.TrimSpace(os.Getenv("WAYLAND_DISPLAY")) == "" {
		return nil, errors.New(i18n.T(
			"当前 Linux 处于无图形桌面环境（未检测到 DISPLAY/WAYLAND_DISPLAY），无法打开图形界面；请改用命令行模式：agent-onboard --cli",
			"No graphical display detected on Linux (DISPLAY/WAYLAND_DISPLAY unset); use CLI mode instead: agent-onboard --cli",
		))
	}
	bin := "xdg-open"
	if runtime.GOOS == "darwin" {
		bin = "open"
	}
	cmd := exec.Command(bin, targetURL)
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf(i18n.T("无法打开浏览器窗口（%w），请改用命令行模式：agent-onboard --cli", "failed to open browser window (%w); use CLI mode instead: agent-onboard --cli"), err)
	}
	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()
	select {
	case err := <-waitCh:
		if err != nil {
			return nil, fmt.Errorf(i18n.T("浏览器启动命令执行失败（%w），请改用命令行模式：agent-onboard --cli", "browser launcher exited with error (%w); use CLI mode instead: agent-onboard --cli"), err)
		}
	case <-time.After(800 * time.Millisecond):
	}
	return func() {}, nil
}

func spawnRestartedGUIWorker(exePath string, x, y int, hasPos bool) error {
	extraEnv := []string{
		"AGENT_ONBOARD_GUI_WORKER=1",
	}
	if hasPos {
		extraEnv = append(extraEnv, fmt.Sprintf("%s=%d,%d", envGUIPos, x, y))
	}
	cmd := exec.Command(exePath, "gui")
	cmd.Env = append(os.Environ(), extraEnv...)
	if err := cmd.Start(); err != nil {
		return err
	}
	_ = cmd.Process.Release()
	return nil
}
