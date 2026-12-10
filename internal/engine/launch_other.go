//go:build !windows

package engine

import (
	"errors"
	"os/exec"
	"runtime"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/i18n"
)

func escapeAppleScriptString(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	return strings.ReplaceAll(s, `"`, `\"`)
}

func defaultLaunchWorkspace(req WorkspaceLaunchRequest) error {
	targetBin := strings.TrimSpace(req.BinaryPath)
	if targetBin == "" {
		targetBin = strings.TrimSpace(req.BinaryName)
	}
	if targetBin == "" {
		return errors.New(i18n.T("未指定要启动的助手命令", "assistant command to launch is not specified"))
	}
	if runtime.GOOS == "darwin" {
		shellCmd := formatDarwinTerminalCommand(req, targetBin)
		script := `tell application "Terminal" to do script "` + escapeAppleScriptString(shellCmd) + `"`
		c := exec.Command("osascript", "-e", script)
		c.Dir = req.WorkspaceDir
		c.Env = req.MergedEnv
		if err := c.Start(); err != nil {
			return err
		}
		if c.Process != nil {
			_ = c.Process.Release()
		}
		return nil
	}
	return errors.New(i18n.T("当前非图形终端环境不支持自动弹出新窗口", "opening a new terminal window automatically is not supported in this non-graphical environment"))
}
