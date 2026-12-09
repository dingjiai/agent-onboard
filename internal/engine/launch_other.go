//go:build !windows

package engine

import (
	"errors"
	"os/exec"
	"runtime"
	"strings"
)

func escapeAppleScriptString(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	return strings.ReplaceAll(s, `"`, `\"`)
}

func defaultLaunchWorkspace(req WorkspaceLaunchRequest) error {
	targetBin := strings.TrimSpace(req.BinaryName)
	if targetBin == "" {
		return errors.New("未指定要启动的助手命令")
	}
	if runtime.GOOS == "darwin" {
		script := `tell application "Terminal" to do script "cd " & quoted form of "` +
			escapeAppleScriptString(req.WorkspaceDir) +
			`" & " && ` + escapeAppleScriptString(targetBin) + `"`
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
	return errors.New("当前非图形终端环境不支持自动弹出新窗口")
}
