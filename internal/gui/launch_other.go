//go:build !windows

package gui

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"

	"github.com/dingjiai/agent-onboard/internal/i18n"
)

func LaunchAppWindow(targetURL string) (func(), error) {
	bin := "xdg-open"
	if runtime.GOOS == "darwin" {
		bin = "open"
	}
	cmd := exec.Command(bin, targetURL)
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf(i18n.T("无法打开浏览器窗口（%w），请手动访问：%s", "failed to open browser window (%w); open manually: %s"), err, targetURL)
	}
	go func() { _ = cmd.Wait() }()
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
