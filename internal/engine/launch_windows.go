//go:build windows

package engine

import (
	"fmt"
	"os/exec"
	"strings"
	"syscall"

	"github.com/dingjiai/agent-onboard/internal/cmdutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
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
	attr := &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_CONSOLE}
	if psExe != "" {
		psCmd := formatPowerShellLaunchCommand(targetBin, req.Args)
		c = exec.Command(psExe, "-NoProfile", "-NoExit", "-ExecutionPolicy", "Bypass", "-Command", psCmd)
	} else {
		cmdExe := cmdutil.ResolveSystemExe(nil, "cmd.exe")
		cmdLine, err := formatCmdLaunchCommandLine(cmdExe, targetBin, req.Args)
		if err != nil {
			return fmt.Errorf(i18n.T("启动终端进程失败：%w", "failed to start terminal process: %w"), err)
		}
		c = exec.Command(cmdExe)
		attr.CmdLine = cmdLine
	}
	c.Dir = req.WorkspaceDir
	c.Env = req.MergedEnv
	c.SysProcAttr = attr

	if err := c.Start(); err != nil {
		return fmt.Errorf(i18n.T("启动终端进程失败：%w", "failed to start terminal process: %w"), err)
	}
	if c.Process != nil {
		_ = c.Process.Release()
	}
	return nil
}
