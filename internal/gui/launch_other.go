//go:build !windows

package gui

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
)

func LaunchAppWindow(targetURL string) (func(), error) {
	_, cleanup, err := launchAppWindowWithProfile(targetURL)
	return cleanup, err
}

func launchAppWindowWithProfile(targetURL string) (string, func(), error) {
	bin := "xdg-open"
	if runtime.GOOS == "darwin" {
		bin = "open"
	}
	cmd := exec.Command(bin, targetURL)
	if err := cmd.Start(); err != nil {
		return "", nil, fmt.Errorf("无法打开浏览器窗口（%w），请手动访问：%s", err, targetURL)
	}
	go func() { _ = cmd.Wait() }()
	return "", func() {}, nil
}

func spawnRestartedGUIWorker(exePath, addr, token, profileDir string) error {
	extraEnv := []string{
		"AGENT_ONBOARD_GUI_WORKER=1",
		envGUIAddr + "=" + addr,
		envGUIToken + "=" + token,
		envGUIReattach + "=1",
	}
	if strings.TrimSpace(profileDir) != "" {
		extraEnv = append(extraEnv, envGUIProfileDir+"="+profileDir)
	}
	cmd := exec.Command(exePath, "gui")
	cmd.Env = append(os.Environ(), extraEnv...)
	if err := cmd.Start(); err != nil {
		return err
	}
	_ = cmd.Process.Release()
	return nil
}
