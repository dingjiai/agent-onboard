//go:build windows

package engine

import (
	"fmt"
	"os/exec"
	"strings"
	"syscall"

	"github.com/dingjiai/agent-onboard/internal/cmdutil"
	"golang.org/x/sys/windows"
)

// defaultLaunchWorkspace spawns a fresh standalone console window directly with
// CREATE_NEW_CONSOLE so the child PowerShell/cmd inherits req.MergedEnv (including
// freshly written user PATH and CLAUDE_CODE_GIT_BASH_PATH) without wt.exe IPC env drops.
func defaultLaunchWorkspace(req WorkspaceLaunchRequest) error {
	targetBin := strings.TrimSpace(req.BinaryPath)
	if targetBin == "" {
		targetBin = strings.TrimSpace(req.BinaryName)
	}
	if targetBin == "" {
		targetBin = "codex"
	}

	psExe := cmdutil.ResolveSystemExe(nil, `WindowsPowerShell\v1.0\powershell.exe`)
	if psExe == "" {
		if found, err := exec.LookPath("powershell.exe"); err == nil {
			psExe = found
		}
	}

	var c *exec.Cmd
	if psExe != "" {
		psCmd := "& '" + strings.ReplaceAll(targetBin, "'", "''") + "'"
		c = exec.Command(psExe, "-NoProfile", "-NoExit", "-ExecutionPolicy", "Bypass", "-Command", psCmd)
	} else {
		cmdExe := cmdutil.ResolveSystemExe(nil, "cmd.exe")
		cmdTarget := targetBin
		if strings.ContainsAny(cmdTarget, " \t") && !strings.HasPrefix(cmdTarget, `"`) {
			cmdTarget = `"` + cmdTarget + `"`
		}
		c = exec.Command(cmdExe, "/k", cmdTarget)
	}
	c.Dir = req.WorkspaceDir
	c.Env = req.MergedEnv
	c.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_CONSOLE}

	if err := c.Start(); err != nil {
		return fmt.Errorf("启动终端进程失败：%w", err)
	}
	if c.Process != nil {
		_ = c.Process.Release()
	}
	return nil
}
